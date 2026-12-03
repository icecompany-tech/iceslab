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
	redis   *redis.Client
}

// NewDBStore wraps the old backend's stores.
func NewDBStore(pool *pgxpool.Pool, client *redis.Client) *DBStore {
	return &DBStore{queries: sqlcgen.New(pool), redis: client}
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
	var scopes []string
	// The old hook takes anything that is not an array as no scopes
	// (auth.hook.ts:104), which reads as a full token.
	if err := json.Unmarshal(row.Scopes, &scopes); err != nil {
		scopes = nil
	}
	out := TokenRow{ID: uuidString(row.ID), Name: row.Name, Scopes: scopes}
	if row.CreatedByAdminID.Valid {
		out.AdminID = uuidString(row.CreatedByAdminID)
	}
	if row.LastUsedAt.Valid {
		out.LastUsed, out.HasLast = row.LastUsedAt.Time, true
	}
	return out, true, nil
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
	return AdminRow{ID: uuidString(row.ID), Role: row.Role, Deleted: row.DeletedAt.Valid}, true, nil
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
