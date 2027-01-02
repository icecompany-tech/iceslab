package auth

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/redis/go-redis/v9"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/access/auth/sqlcgen"
)

// sessionCheckTimeout is the old check's wait (auth/revoked-tokens.ts:26).
const sessionCheckTimeout = 2 * time.Second

// DBStore reads the old backend's tables and revocation keys.
type DBStore struct {
	queries *sqlcgen.Queries
	pool    *pgxpool.Pool
	redis   *redis.Client
}

// NewDBStore wraps the old backend's stores.
func NewDBStore(pool *pgxpool.Pool, client *redis.Client) *DBStore {
	return &DBStore{queries: sqlcgen.New(pool), pool: pool, redis: client}
}

// TokenByHash finds an API token by its hash.
func (s *DBStore) TokenByHash(ctx context.Context, hash string) (TokenRow, bool, error) {
	row, err := s.queries.APITokenByHash(ctx, hash)
	if errors.Is(err, pgx.ErrNoRows) {
		return TokenRow{}, false, nil
	}
	if err != nil {
		return TokenRow{}, false, fmt.Errorf("api token by hash: %w", err)
	}
	scopes, _ := grantStrings(row.Scopes)
	out := TokenRow{
		ID: uuidString(row.ID), Name: row.Name,
		Scopes: scopes, Operations: readOperations(row.Operations),
	}
	if row.CreatedByAdminID.Valid {
		out.AdminID = uuidString(row.CreatedByAdminID)
	}
	if row.LastUsedAt.Valid {
		out.LastUsed, out.HasLast = row.LastUsedAt.Time, true
	}
	return out, true, nil
}

// An explicit operations value must be an array of strings. Only SQL NULL
// leaves the resource scopes unrestricted by an operation selection.
func readOperations(raw []byte) []string {
	if raw == nil {
		return nil
	}
	if operations, valid := grantStrings(raw); valid {
		return operations
	}
	return []string{}
}

// The TypeScript scope check uses Array.isArray, length and includes. An
// invalid member grants no scope but still counts towards a nonempty array.
func grantStrings(raw []byte) ([]string, bool) {
	var members []json.RawMessage
	if err := json.Unmarshal(raw, &members); err != nil || members == nil {
		return nil, false
	}
	values := make([]string, len(members))
	valid := true
	for i, member := range members {
		var value *string
		if err := json.Unmarshal(member, &value); err != nil || value == nil {
			valid = false
			continue
		}
		values[i] = *value
	}
	return values, valid
}

// TouchToken writes a token's last use.
func (s *DBStore) TouchToken(ctx context.Context, id string, at time.Time) error {
	parsed, err := pgUUID(id)
	if err != nil {
		return err
	}
	if err := s.queries.TouchAPIToken(ctx, sqlcgen.TouchAPITokenParams{
		ID:         parsed,
		LastUsedAt: pgtype.Timestamptz{Time: at, Valid: true},
	}); err != nil {
		return fmt.Errorf("touch api token: %w", err)
	}
	return nil
}

// AdminByID reads an admin, deleted or not.
func (s *DBStore) AdminByID(ctx context.Context, id string) (AdminRow, bool, error) {
	parsed, err := pgUUID(id)
	if err != nil {
		return AdminRow{}, false, err
	}
	row, err := s.queries.AdminByID(ctx, parsed)
	if errors.Is(err, pgx.ErrNoRows) {
		return AdminRow{}, false, nil
	}
	if err != nil {
		return AdminRow{}, false, fmt.Errorf("admin by id: %w", err)
	}
	return AdminRow{ID: uuidString(row.ID), Role: row.Role, Label: row.Username, Deleted: row.DeletedAt.Valid}, true, nil
}

// SessionState reads both revocation keys at once (auth/revoked-tokens.ts:47-60).
func (s *DBStore) SessionState(ctx context.Context, jti, adminID string, issuedMs float64) (SessionState, error) {
	ctx, cancel := context.WithTimeout(ctx, sessionCheckTimeout)
	defer cancel()
	vals, err := s.redis.MGet(ctx, "auth:revoked:"+jti, "auth:sessions-ended:"+adminID).Result()
	if err != nil {
		return SessionLive, fmt.Errorf("revocation keys: %w", err)
	}
	if len(vals) == 2 && vals[0] != nil {
		return SessionSignedOut, nil
	}
	if len(vals) == 2 && vals[1] != nil {
		if text, ok := vals[1].(string); ok {
			if ended, err := strconv.ParseFloat(text, 64); err == nil && issuedMs <= ended {
				return SessionEnded, nil
			}
		}
	}
	return SessionLive, nil
}

func pgUUID(id string) (pgtype.UUID, error) {
	parsed, err := uuid.Parse(id)
	if err != nil {
		return pgtype.UUID{}, fmt.Errorf("uuid: %w", err)
	}
	return pgtype.UUID{Bytes: parsed, Valid: true}, nil
}

func uuidString(v pgtype.UUID) string {
	return uuid.UUID(v.Bytes).String()
}

func (s *DBStore) operatorForLogin(ctx context.Context, username string) (operatorLogin, bool, error) {
	row, err := s.queries.OperatorForLogin(ctx, username)
	if errors.Is(err, pgx.ErrNoRows) {
		return operatorLogin{}, false, nil
	}
	if err != nil {
		return operatorLogin{}, false, fmt.Errorf("read operator for login: %w", err)
	}
	return operatorLogin{
		profile: operatorProfile{id: uuid.UUID(row.ID.Bytes), username: row.Username, role: row.Role,
			createdAt: row.CreatedAt.Time, updatedAt: row.UpdatedAt.Time},
		passwordHash: row.PasswordHash, totpSecret: row.TotpSecret.String, totpEnabled: row.TotpEnabled,
		lastStep: row.TotpLastUsedStep.Int32, hasLastStep: row.TotpLastUsedStep.Valid,
	}, true, nil
}

func (s *DBStore) operatorProfile(ctx context.Context, id uuid.UUID) (operatorProfile, bool, error) {
	row, err := s.queries.OperatorProfile(ctx, pgtype.UUID{Bytes: id, Valid: true})
	if errors.Is(err, pgx.ErrNoRows) {
		return operatorProfile{}, false, nil
	}
	if err != nil {
		return operatorProfile{}, false, fmt.Errorf("read signed-in operator: %w", err)
	}
	return operatorProfile{id: uuid.UUID(row.ID.Bytes), username: row.Username, role: row.Role,
		createdAt: row.CreatedAt.Time, updatedAt: row.UpdatedAt.Time}, true, nil
}

func (s *DBStore) operatorRegistrationOpen(ctx context.Context) (bool, error) {
	open, err := s.queries.OperatorRegistrationOpen(ctx)
	if err != nil {
		return false, fmt.Errorf("discover operator registration: %w", err)
	}
	return open, nil
}

func (s *DBStore) operatorLoginStillCurrent(ctx context.Context, row operatorLogin, step int32, at time.Time) (bool, error) {
	id := pgtype.UUID{Bytes: row.profile.id, Valid: true}
	if !row.totpEnabled {
		current, err := s.queries.OperatorPasswordStillCurrent(ctx, sqlcgen.OperatorPasswordStillCurrentParams{
			ID: id, PasswordHash: row.passwordHash, Role: row.profile.role,
		})
		if err != nil {
			return false, fmt.Errorf("check current operator login: %w", err)
		}
		return current, nil
	}
	rows, err := s.queries.ConsumeOperatorTOTP(ctx, sqlcgen.ConsumeOperatorTOTPParams{
		ID: id, Secret: row.totpSecret, PasswordHash: row.passwordHash, Role: row.profile.role,
		Step: step, UpdatedAt: pgtype.Timestamptz{Time: at, Valid: true},
	})
	if err != nil {
		return false, fmt.Errorf("consume operator two-factor step: %w", err)
	}
	return rows == 1, nil
}

const countOperatorRate = `
local count = redis.call('INCR', KEYS[1])
if count == 1 then
  redis.call('PEXPIRE', KEYS[1], ARGV[1])
  return {count, tonumber(ARGV[1])}
end
return {count, redis.call('PTTL', KEYS[1])}`

func (s *DBStore) operatorRouteRate(ctx context.Context, route, peer string, limit int64, window time.Duration) (loginRate, error) {
	ctx, cancel := context.WithTimeout(ctx, sessionCheckTimeout)
	defer cancel()
	// Matches the existing @fastify/rate-limit Redis child store.
	key := "fastify-rate-limit-" + route + "-" + peer
	reply, err := s.redis.Eval(ctx, countOperatorRate, []string{key}, window.Milliseconds()).Int64Slice()
	if err != nil {
		return loginRate{}, fmt.Errorf("count operator requests: %w", err)
	}
	if len(reply) != 2 {
		return loginRate{}, fmt.Errorf("invalid operator rate-counter response")
	}
	return loginRate{remaining: max(0, limit-reply[0]), reset: max(0, (reply[1]+999)/1000),
		refused: reply[0] > limit}, nil
}

const operatorLockTTL = `
local count = tonumber(redis.call('GET', KEYS[1]))
if count and count >= tonumber(ARGV[1]) then
  local ttl = redis.call('TTL', KEYS[1])
  if ttl > 0 then return ttl end
  return 60
end
return 0`

const recordOperatorFailure = `
local count = redis.call('INCR', KEYS[1])
local maxFailures = tonumber(ARGV[1])
if count >= maxFailures then
  redis.call('EXPIRE', KEYS[1], ARGV[3])
elseif count == 1 then
  redis.call('EXPIRE', KEYS[1], ARGV[2])
end
if count == maxFailures then return 1 end
return 0`

func (s *DBStore) operatorLock(ctx context.Context, key string, failures int) (int64, error) {
	ctx, cancel := context.WithTimeout(ctx, sessionCheckTimeout)
	defer cancel()
	ttl, err := s.redis.Eval(ctx, operatorLockTTL, []string{key}, failures).Int64()
	if err != nil {
		return 0, fmt.Errorf("check operator login lock: %w", err)
	}
	return ttl, nil
}

func (s *DBStore) operatorLoginFailed(ctx context.Context, key string, cfg SessionConfig) (bool, error) {
	ctx, cancel := context.WithTimeout(ctx, sessionCheckTimeout)
	defer cancel()
	locked, err := s.redis.Eval(ctx, recordOperatorFailure, []string{key}, cfg.LockoutFailures,
		int64(cfg.LockoutWindow/time.Second), int64(cfg.LockoutDuration/time.Second)).Int64()
	if err != nil {
		return false, fmt.Errorf("record operator login failure: %w", err)
	}
	return locked == 1, nil
}

func (s *DBStore) clearOperatorFailures(ctx context.Context, key string) error {
	ctx, cancel := context.WithTimeout(ctx, sessionCheckTimeout)
	defer cancel()
	if err := s.redis.Del(ctx, key).Err(); err != nil {
		return fmt.Errorf("clear operator login failures: %w", err)
	}
	return nil
}

func (s *DBStore) revokeOperatorSession(ctx context.Context, jti string, ttl time.Duration) error {
	ctx, cancel := context.WithTimeout(ctx, sessionCheckTimeout)
	defer cancel()
	if err := s.redis.Set(ctx, "auth:revoked:"+jti, "1", ttl).Err(); err != nil {
		return fmt.Errorf("revoke operator session: %w", err)
	}
	return nil
}

type AccountAuditDB = sqlcgen.DBTX

// AccountAudit describes an account mutation without credentials or enrollment material.
type AccountAudit struct {
	AdminID                              uuid.UUID
	AdminLabel, Action, Outcome, Refusal string
}

func (s *Sessions) writeAccountAudit(ctx context.Context, db AccountAuditDB, admin operatorProfile, action, refusal string) error {
	if s.cfg.RecordAccountChange == nil {
		return errors.New("operator account journal is unavailable")
	}
	event := AccountAudit{AdminID: admin.id, AdminLabel: admin.username, Action: action, Outcome: "ok"}
	if refusal != "" {
		event.Outcome, event.Refusal = "refused", refusal
	}
	if err := s.cfg.RecordAccountChange(ctx, db, event); err != nil {
		return fmt.Errorf("record operator account change: %w", err)
	}
	return nil
}

func (s *Sessions) bootstrapOperator(ctx context.Context, username, hash string, at time.Time) (operatorProfile, bool, error) {
	var out operatorProfile
	var open bool
	id, err := uuid.NewRandom()
	if err != nil {
		return out, false, fmt.Errorf("create operator identifier: %w", err)
	}
	err = pgx.BeginTxFunc(ctx, s.store.pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
		q := s.store.queries.WithTx(tx)
		if err := q.LockOperatorBootstrap(ctx); err != nil {
			return fmt.Errorf("lock operator bootstrap: %w", err)
		}
		var err error
		open, err = q.OperatorRegistrationOpen(ctx)
		if err != nil {
			return fmt.Errorf("check registration under bootstrap lock: %w", err)
		}
		if !open {
			return nil
		}
		row, err := q.CreateBootstrapOperator(ctx, sqlcgen.CreateBootstrapOperatorParams{
			ID: pgtype.UUID{Bytes: id, Valid: true}, Username: username, PasswordHash: hash, CreatedAt: operatorTimestamp(at),
		})
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" {
			return errOperatorNameTaken
		}
		if err != nil {
			return fmt.Errorf("insert first operator: %w", err)
		}
		out = operatorProfile{id: uuid.UUID(row.ID.Bytes), username: row.Username, role: row.Role,
			createdAt: row.CreatedAt.Time, updatedAt: row.UpdatedAt.Time}
		return s.writeAccountAudit(ctx, tx, out, actionRegisterOperator, "")
	})
	if err != nil {
		return operatorProfile{}, false, fmt.Errorf("bootstrap operator: %w", err)
	}
	return out, open, nil
}

func operatorTimestamp(at time.Time) pgtype.Timestamptz {
	return pgtype.Timestamptz{Time: at.UTC().Truncate(time.Millisecond), Valid: true}
}

func (s *DBStore) operatorCredentials(ctx context.Context, id uuid.UUID) (operatorLogin, bool, error) {
	row, err := s.queries.OperatorCredentials(ctx, pgtype.UUID{Bytes: id, Valid: true})
	if errors.Is(err, pgx.ErrNoRows) {
		return operatorLogin{}, false, nil
	}
	if err != nil {
		return operatorLogin{}, false, fmt.Errorf("read operator credentials: %w", err)
	}
	return operatorLogin{
		profile: operatorProfile{id: uuid.UUID(row.ID.Bytes), username: row.Username, role: row.Role,
			createdAt: row.CreatedAt.Time, updatedAt: row.UpdatedAt.Time},
		passwordHash: row.PasswordHash, totpSecret: row.TotpSecret.String, totpEnabled: row.TotpEnabled,
		lastStep: row.TotpLastUsedStep.Int32, hasLastStep: row.TotpLastUsedStep.Valid,
	}, true, nil
}

func (s *DBStore) setPendingOperatorTOTP(ctx context.Context, row operatorLogin, secret string, at time.Time) (bool, error) {
	count, err := s.queries.SetPendingOperatorTOTP(ctx, sqlcgen.SetPendingOperatorTOTPParams{
		ID: pgtype.UUID{Bytes: row.profile.id, Valid: true}, Secret: secret, PriorSecret: row.totpSecret,
		PasswordHash: row.passwordHash, UpdatedAt: operatorTimestamp(at),
	})
	if err != nil {
		return false, fmt.Errorf("set pending two-factor secret: %w", err)
	}
	return count == 1, nil
}

func (s *Sessions) setOperatorTOTP(ctx context.Context, row operatorLogin, step int32, enabled bool, at time.Time, action string) (bool, error) {
	var changed bool
	err := pgx.BeginFunc(ctx, s.store.pool, func(tx pgx.Tx) error {
		count, err := s.store.queries.WithTx(tx).SetOperatorTOTP(ctx, sqlcgen.SetOperatorTOTPParams{
			ID: pgtype.UUID{Bytes: row.profile.id, Valid: true}, Enabled: enabled, Step: step,
			UpdatedAt: operatorTimestamp(at), PasswordHash: row.passwordHash, Secret: row.totpSecret,
		})
		if err != nil {
			return fmt.Errorf("write operator two-factor state: %w", err)
		}
		changed = count == 1
		if !changed {
			return nil
		}
		return s.writeAccountAudit(ctx, tx, row.profile, action, "")
	})
	if err != nil {
		return false, fmt.Errorf("change operator two-factor state: %w", err)
	}
	return changed, nil
}

func (s *Sessions) changeOperatorPassword(ctx context.Context, row operatorLogin, hash string, step int32, issued time.Duration) (bool, error) {
	var changed bool
	err := pgx.BeginFunc(ctx, s.store.pool, func(tx pgx.Tx) error {
		at := s.verifier.clock.Now()
		count, err := s.store.queries.WithTx(tx).ChangeOperatorPassword(ctx, sqlcgen.ChangeOperatorPasswordParams{
			ID: pgtype.UUID{Bytes: row.profile.id, Valid: true}, NewHash: hash, OldHash: row.passwordHash,
			Secret: row.totpSecret, TotpEnabled: row.totpEnabled, Step: step, UpdatedAt: operatorTimestamp(at),
		})
		if err != nil {
			return fmt.Errorf("write new operator password: %w", err)
		}
		changed = count == 1
		if !changed {
			return nil
		}
		if err := s.writeAccountAudit(ctx, tx, row.profile, actionOperatorPassword, ""); err != nil {
			return err
		}
		// Publish the shared Fastify marker while the credential row is locked.
		// A Redis refusal aborts both the password and its success audit.
		return s.store.endOperatorSessions(ctx, row.profile.id, s.verifier.clock.Now(), max(issued, s.cfg.TokenTTL)+time.Minute)
	})
	if err != nil {
		return false, fmt.Errorf("change operator password: %w", err)
	}
	return changed, nil
}

func (s *DBStore) endOperatorSessions(ctx context.Context, admin uuid.UUID, at time.Time, ttl time.Duration) error {
	const mark = `
local previous = redis.call('GET', KEYS[1])
local remaining = redis.call('PTTL', KEYS[1])
local expiry = math.max(remaining, tonumber(ARGV[2]))
if previous and (tonumber(previous) or 0) > tonumber(ARGV[1]) then
  redis.call('PEXPIRE', KEYS[1], expiry)
else
  redis.call('PSETEX', KEYS[1], expiry, ARGV[1])
end
return 1`
	ctx, cancel := context.WithTimeout(ctx, sessionCheckTimeout)
	defer cancel()
	if err := s.redis.Eval(ctx, mark, []string{"auth:sessions-ended:" + admin.String()}, at.UnixMilli(), ttl.Milliseconds()).Err(); err != nil {
		return fmt.Errorf("end prior operator sessions: %w", err)
	}
	return nil
}
