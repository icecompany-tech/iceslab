// Package users serves the user roster, subscription snapshot and membership changes.
package users

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	fleet "github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/contract"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
	metering "github.com/icecompany-tech/iceslab/apps/panel/internal/metering/contract"
	routing "github.com/icecompany-tech/iceslab/apps/panel/internal/routing/contract"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/contract"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/users/orphan"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/users/resetwindow"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/users/sqlcgen"
)

type lifecycleAudit interface {
	RecordUserAudit(context.Context, pgx.Tx, UserAudit) error
}

func (w *UserWriter) auditUser(ctx context.Context, tx pgx.Tx, event UserAudit) error {
	audit, ok := w.effects.(lifecycleAudit)
	if !ok {
		return ErrUserUpdateEffectsMissing
	}
	if err := audit.RecordUserAudit(ctx, tx, event); err != nil {
		return fmt.Errorf("record subscriber audit: %w", err)
	}
	return nil
}

func (w *UserWriter) lifecycleEvent(ctx context.Context, tx pgx.Tx, event UserUpdateEvent) error {
	if w.effects == nil {
		return ErrUserUpdateEffectsMissing
	}
	if err := w.effects.EnqueueUserUpdate(ctx, tx, event); err != nil {
		return fmt.Errorf("enqueue subscriber lifecycle: %w", err)
	}
	return nil
}

func (w *UserWriter) CreateUser(ctx context.Context, in CreateUserInput) (User, error) {
	id := uuid.New()
	var result User
	err := pgx.BeginTxFunc(ctx, w.db, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
		q := sqlcgen.New(tx)
		if err := contract.LockMembership(ctx, tx, id); err != nil {
			return fmt.Errorf("serialize subscriber creation: %w", err)
		}
		var sourceSHA *string
		if in.SourceID != nil && *in.SourceID != "" {
			sum := sha256.Sum256([]byte(*in.SourceID))
			sourceSHA = new(hex.EncodeToString(sum[:]))
		}
		conflicts, err := q.UserCreateConflicts(ctx, sqlcgen.UserCreateConflictsParams{Username: in.Username, Token: in.ImportedToken, SourceSha: sourceSHA})
		if err != nil {
			return fmt.Errorf("check subscriber uniqueness: %w", err)
		}
		switch {
		case conflicts.TakenName:
			return errUsernameTaken
		case conflicts.TakenToken:
			return errImportedTokenTaken
		case conflicts.ErasedSource:
			return errSourceErased
		}
		if own := in.CustomRoutingPresetID.Value; own != nil {
			names, err := routing.NewPresets(tx).Names(ctx, []uuid.UUID{*own})
			if err != nil {
				return fmt.Errorf("find subscriber preset: %w", err)
			}
			if _, ok := names[*own]; !ok {
				return ErrUserRoutingPresetNotFound
			}
		}
		if in.OutOfRangeField != "" {
			return ErrUserUpdateOutOfRange
		}
		creds, err := freshCredentials()
		if err != nil {
			return err
		}
		if in.ImportedToken != nil {
			creds.token = *in.ImportedToken
		}
		if in.VLESSID != nil {
			creds.xray = *in.VLESSID
		}
		now := w.clock.Now().UTC().Truncate(time.Millisecond)
		created := now
		if in.CreatedAt != nil {
			created = *in.CreatedAt
		}
		expiry := in.ExpireAt.Value
		if expiry == nil && in.ExpireDays != nil {
			at, err := addDays(now, *in.ExpireDays)
			if err != nil {
				return err
			}
			expiry = &at
		}
		var limit *int64
		if value := in.TrafficLimitGb.Value; value != nil {
			if *value <= 0 || *value > math.MaxInt64/bytesPerGiB {
				return ErrUserUpdateOutOfRange
			}
			limit = new(*value * bytesPerGiB)
		}
		strategy := "no_reset"
		if in.TrafficLimitStrategy != nil {
			strategy = *in.TrafficLimitStrategy
		}
		protocols := updateProtocols()
		if in.EnabledProtocols != nil {
			protocols = *in.EnabledProtocols
		}
		encoded, err := json.Marshal(protocols)
		if err != nil {
			return fmt.Errorf("encode subscriber protocols: %w", err)
		}
		err = q.InsertOperatorUser(ctx, sqlcgen.InsertOperatorUserParams{ID: id, ShortID: creds.short, Username: in.Username,
			SubscriptionToken: creds.token, HysteriaPassword: creds.hysteria, NaivePassword: creds.naive, XrayUuid: creds.xray,
			AmneziawgPrivateKey: creds.wgPrivate, AmneziawgPublicKey: creds.wgPublic,
			TrafficLimitBytes: limit, TrafficLimitStrategy: strategy, ExpireAt: expiry, SourceID: in.SourceID,
			HwidDeviceLimit: in.HwidDeviceLimit.Value, RoutingPreset: in.RoutingPreset.Value, CustomRoutingPresetID: in.CustomRoutingPresetID.Value,
			Description: in.Description.Value, Tag: in.Tag.Value, TelegramID: in.TelegramID.Value, Email: in.Email.Value,
			EnabledProtocols: encoded, CreatedAt: created, UpdatedAt: now})
		if err != nil {
			return createStorageError(err)
		}
		if err := metering.EnsureUserTraffic(ctx, tx, id); err != nil {
			return fmt.Errorf("initialize subscriber traffic: %w", err)
		}
		var assigned []uuid.UUID
		if in.GroupIDs != nil {
			assigned = *in.GroupIDs
		}
		ids, err := normaliseMembership(assigned)
		if err != nil {
			return err
		}
		if len(assigned) != 0 {
			ids = assigned
		}
		if err := replaceLockedMembership(ctx, tx, id, ids, len(assigned) == 0); err != nil {
			return err
		}
		if err := w.lifecycleEvent(ctx, tx, UserUpdateEvent{UserID: id, Lifecycle: "user.created", Username: in.Username, ReconcileMembership: true}); err != nil {
			return err
		}
		result, err = userEditResult(ctx, tx, &DBStore{queries: q}, id)
		return err
	})
	if err != nil {
		return User{}, safeLifecycleError(err)
	}
	if w.OnAccessCommitted != nil {
		w.OnAccessCommitted()
	}
	return result, nil
}

func createStorageError(err error) error {
	var pgerr *pgconn.PgError
	if errors.As(err, &pgerr) {
		if pgerr.Code == "23505" {
			switch pgerr.ConstraintName {
			case "users_username_active_key":
				return errUsernameTaken
			case "users_subscription_token_key":
				return errImportedTokenTaken
			case "users_source_id_key":
				return errSourceIDTaken
			case "users_short_id_key":
				return errShortIDTaken
			default:
				return errUnknownUnique
			}
		}
		if pgerr.Code == "23503" && pgerr.ConstraintName == "users_custom_routing_preset_id_fkey" {
			return ErrUserRoutingPresetNotFound
		}
	}
	return errLifecycleWrite
}

func safeLifecycleError(err error) error {
	for _, cause := range []error{errUsernameTaken, errImportedTokenTaken, errSourceErased, errSourceIDTaken, errShortIDTaken, errUnknownUnique,
		ErrMembershipUserNotFound, ErrMembershipSquadNotFound, ErrMembershipDuplicate, ErrUserRoutingPresetNotFound, ErrUserUpdateOutOfRange,
		ErrUserUpdateEffectsMissing, errRetrySubscriptionToken, context.Canceled, context.DeadlineExceeded} {
		if errors.Is(err, cause) {
			return cause
		}
	}
	// Never propagate PostgreSQL details, which may carry keys or subscription tokens.
	return errLifecycleWrite
}

func (w *UserWriter) DeleteUser(ctx context.Context, id uuid.UUID) error {
	err := pgx.BeginTxFunc(ctx, w.db, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
		return w.deleteUser(ctx, tx, id, true)
	})
	if err != nil {
		return safeLifecycleError(err)
	}
	return nil
}

func lifecycleRow(ctx context.Context, tx pgx.Tx, id uuid.UUID) (sqlcgen.UserBeforeLifecycleEditRow, error) {
	if err := contract.LockMembership(ctx, tx, id); err != nil {
		return sqlcgen.UserBeforeLifecycleEditRow{}, fmt.Errorf("lock subscriber lifecycle: %w", err)
	}
	row, err := sqlcgen.New(tx).UserBeforeLifecycleEdit(ctx, id)
	if errors.Is(err, pgx.ErrNoRows) {
		return row, ErrMembershipUserNotFound
	}
	if err != nil {
		return row, fmt.Errorf("read subscriber lifecycle: %w", err)
	}
	return row, nil
}

func (w *UserWriter) deleteUser(ctx context.Context, tx pgx.Tx, id uuid.UUID, audit bool) error {
	row, err := lifecycleRow(ctx, tx, id)
	if err != nil {
		return err
	}
	now := w.clock.Now().UTC().Truncate(time.Millisecond)
	if err := sqlcgen.New(tx).MarkUserDeleted(ctx, sqlcgen.MarkUserDeletedParams{At: now, ID: id}); err != nil {
		return fmt.Errorf("mark subscriber deleted: %w", err)
	}
	if err := w.lifecycleEvent(ctx, tx, UserUpdateEvent{UserID: id, Lifecycle: "user.deleted", ReconcileMembership: true}); err != nil {
		return err
	}
	if audit {
		detail, err := json.Marshal(map[string]string{"erasedAfter": now.AddDate(0, 0, 30).Format("2006-01-02T15:04:05.000Z")})
		if err != nil {
			return fmt.Errorf("encode subscriber deletion: %w", err)
		}
		return w.auditUser(ctx, tx, UserAudit{Action: "user.delete", TargetID: &id, TargetLabel: auditUserName(row.Username), Detail: detail})
	}
	return nil
}

func (w *UserWriter) ReissueCredentials(ctx context.Context, id uuid.UUID) (User, error) {
	var result User
	for range 3 {
		err := pgx.BeginTxFunc(ctx, w.db, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
			row, err := lifecycleRow(ctx, tx, id)
			if err != nil {
				return err
			}
			creds, err := freshCredentials()
			if err != nil {
				return err
			}
			q := sqlcgen.New(tx)
			affected, err := q.ReissueUserCredentials(ctx, sqlcgen.ReissueUserCredentialsParams{ID: id, SubscriptionToken: creds.token,
				XrayUuid: creds.xray, HysteriaPassword: creds.hysteria, NaivePassword: creds.naive, AmneziawgPrivateKey: creds.wgPrivate,
				AmneziawgPublicKey: creds.wgPublic, UpdatedAt: w.clock.Now().UTC().Truncate(time.Millisecond)})
			if err != nil {
				if errors.Is(createStorageError(err), errImportedTokenTaken) {
					return errRetrySubscriptionToken
				}
				return errLifecycleWrite
			}
			if affected == 0 {
				return errRetrySubscriptionToken
			}
			if err := w.lifecycleEvent(ctx, tx, UserUpdateEvent{UserID: id, Changes: []string{"credentials", "subscriptionToken", "subRevokedAt"}, ReconcileMembership: true}); err != nil {
				return err
			}
			if err := w.auditUser(ctx, tx, UserAudit{Action: "user.credentials.reissue", TargetID: &id, TargetLabel: auditUserName(row.Username)}); err != nil {
				return err
			}
			result, err = userEditResult(ctx, tx, &DBStore{queries: q}, id)
			return err
		})
		if err == nil {
			return result, nil
		}
		if !errors.Is(err, errRetrySubscriptionToken) {
			return User{}, safeLifecycleError(err)
		}
	}
	return User{}, ErrSubscriptionTokenCollision
}

func (w *UserWriter) BulkUsers(ctx context.Context, in BulkInput) (BulkResult, error) {
	result := BulkResult{Action: in.Action, Requested: len(in.UserIDs), OK: []uuid.UUID{}, Failed: []BulkFailure{}}
	err := pgx.BeginTxFunc(ctx, w.db, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
		ids := slices.Clone(in.UserIDs)
		slices.SortFunc(ids, func(a, b uuid.UUID) int { return slices.Compare(a[:], b[:]) })
		for _, id := range slices.Compact(ids) {
			if err := contract.LockMembership(ctx, tx, id); err != nil {
				return fmt.Errorf("lock bulk subscriber: %w", err)
			}
		}
		for _, id := range in.UserIDs {
			err := pgx.BeginFunc(ctx, tx, func(item pgx.Tx) error { return w.bulkOne(ctx, item, id, in) })
			if err != nil {
				if ctx.Err() != nil {
					return ctx.Err()
				}
				message := "Subscriber change failed"
				if errors.Is(err, ErrMembershipUserNotFound) {
					message = fmt.Sprintf("User %s not found", id)
				}
				result.Failed = append(result.Failed, BulkFailure{UserID: id, Error: message})
				continue
			}
			result.OK = append(result.OK, id)
		}
		result.Succeeded = len(result.OK)
		fields := map[string]any{"action": in.Action, "requested": len(in.UserIDs), "succeeded": result.Succeeded, "failed": len(result.Failed), "userIds": result.OK}
		if in.Action == "extend" && in.ExpireDays != nil {
			fields["expireDays"] = *in.ExpireDays
		}
		detail, err := json.Marshal(fields)
		if err != nil {
			return fmt.Errorf("encode bulk subscriber result: %w", err)
		}
		return w.auditUser(ctx, tx, UserAudit{Action: "users.bulk", TargetLabel: fmt.Sprintf("%d users", len(in.UserIDs)), Detail: detail})
	})
	if err != nil {
		return BulkResult{}, safeLifecycleError(err)
	}
	return result, nil
}

func (w *UserWriter) bulkOne(ctx context.Context, tx pgx.Tx, id uuid.UUID, in BulkInput) error {
	switch in.Action {
	case "enable", "disable":
		status := "active"
		if in.Action == "disable" {
			status = "disabled"
		}
		_, err := w.updateUser(ctx, tx, id, UpdateUserInput{Status: &status})
		return err
	case "extend":
		row, err := lifecycleRow(ctx, tx, id)
		if err != nil {
			return err
		}
		base := w.clock.Now().UTC().Truncate(time.Millisecond)
		if row.ExpireAt != nil && row.ExpireAt.After(base) {
			base = *row.ExpireAt
		}
		if in.ExpireDays == nil {
			return ErrUserUpdateOutOfRange
		}
		at, err := addDays(base, *in.ExpireDays)
		if err != nil {
			return err
		}
		_, err = w.updateUser(ctx, tx, id, UpdateUserInput{ExpireAt: Field[time.Time]{Set: true, Value: &at}})
		return err
	case "reset-traffic":
		_, err := w.resetTraffic(ctx, tx, id)
		return err
	case "revoke":
		if _, err := lifecycleRow(ctx, tx, id); err != nil {
			return err
		}
		changes, err := saveSubscriptionLink(ctx, sqlcgen.New(tx), id, nil, w.clock.Now().UTC().Truncate(time.Millisecond))
		if err != nil {
			return err
		}
		return w.lifecycleEvent(ctx, tx, UserUpdateEvent{UserID: id, Changes: changes})
	case "delete":
		return w.deleteUser(ctx, tx, id, false)
	default:
		return errors.New("unknown bulk subscriber action")
	}
}

// Reader reads subscription snapshot records from one database transaction.
type Reader struct {
	q *sqlcgen.Queries
}

// NewReader reads through db, a pool or a transaction.
func NewReader(db sqlcgen.DBTX) *Reader {
	return &Reader{q: sqlcgen.New(db)}
}

// TokenSHA256 is how the subscription knows a token without holding it.
func TokenSHA256(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// SnapshotUsers is every user that is not deleted, with its squads, ordered by id.
func (r *Reader) SnapshotUsers(ctx context.Context) ([]contract.UserRecord, error) {
	rows, err := r.q.LiveUsers(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("users: %w", err)
	}
	return r.snapshotRecords(ctx, rows, nil)
}

func (r *Reader) snapshotRecords(ctx context.Context, rows []sqlcgen.LiveUsersRow, id *uuid.UUID) ([]contract.UserRecord, error) {
	members, err := r.q.Memberships(ctx, id)
	if err != nil {
		return nil, fmt.Errorf("memberships: %w", err)
	}
	squads := map[string][]string{}
	for _, m := range members {
		user := m.UserID.String()
		squads[user] = append(squads[user], m.GroupID.String())
	}
	out := make([]contract.UserRecord, 0, len(rows))
	for _, row := range rows {
		id := row.ID.String()
		var protocols []string
		// The column is JSON written by the old backend; a value it would not
		// write reads as no protocols rather than stopping the whole snapshot.
		if err := json.Unmarshal(row.EnabledProtocols, &protocols); err != nil {
			protocols = nil
		}
		squadIDs := squads[id]
		if squadIDs == nil {
			// Grant only recorded memberships, including membership of the system All squad.
			squadIDs = []string{}
		}
		var presetID *string
		if row.CustomRoutingPresetID != nil {
			presetID = new(row.CustomRoutingPresetID.String())
		}
		used := row.TrafficUsedBytes
		out = append(out, contract.UserRecord{
			ID:                   id,
			ShortID:              row.ShortID,
			Username:             row.Username,
			TokenSHA256:          TokenSHA256(row.SubscriptionToken),
			Status:               row.Status,
			ExpireAt:             snapshotTime(row.ExpireAt),
			RevokedAt:            snapshotTime(row.SubRevokedAt),
			TrafficLimitBytes:    row.TrafficLimitBytes,
			TrafficUsedBytes:     &used,
			TrafficLimitStrategy: row.TrafficLimitStrategy,
			HwidDeviceLimit:      row.HwidDeviceLimit,
			HWID: &contract.HWIDSnapshot{
				Limit:        effectiveHWIDLimit(row.HwidDeviceLimit, row.SquadHwidLimit),
				DeviceHashes: row.HwidDeviceHashes,
			},
			RoutingPreset:         row.RoutingPreset,
			CustomRoutingPresetID: presetID,
			EnabledProtocols:      protocols,
			SquadIDs:              squadIDs,
			Credentials: contract.Credentials{
				XrayUUID:            row.XrayUuid.String(),
				HysteriaPassword:    row.HysteriaPassword,
				NaivePassword:       row.NaivePassword,
				AmneziawgPrivateKey: row.AmneziawgPrivateKey,
				AmneziawgPublicKey:  row.AmneziawgPublicKey,
			},
		})
	}
	return out, nil
}

func snapshotTime(t *time.Time) *time.Time {
	if t == nil {
		return nil
	}
	return new(t.UTC())
}

// MembershipQueue inserts reconciliation work in the supplied transaction.
// The worker derives the desired node state from the user ID at execution time.
type MembershipQueue interface {
	EnqueueMembership(ctx context.Context, tx pgx.Tx, userID uuid.UUID) error
}

type membershipDB interface {
	BeginTx(context.Context, pgx.TxOptions) (pgx.Tx, error)
}

type MembershipWriter struct {
	db    membershipDB
	queue MembershipQueue
}

func NewMembershipWriter(db membershipDB, queue MembershipQueue) *MembershipWriter {
	return &MembershipWriter{db: db, queue: queue}
}

// ReplaceMembership replaces the complete set for a live user, returning the
// committed IDs in UUID order. Empty input selects the system All squad.
func (w *MembershipWriter) ReplaceMembership(ctx context.Context, userID uuid.UUID, squadIDs []uuid.UUID) ([]uuid.UUID, error) {
	if w.queue == nil {
		return nil, ErrMembershipQueueMissing
	}
	ids, err := normaliseMembership(squadIDs)
	if err != nil {
		return nil, err
	}
	err = pgx.BeginTxFunc(ctx, w.db, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
		if err := contract.LockMembership(ctx, tx, userID); err != nil {
			return fmt.Errorf("serialize membership replacement: %w", err)
		}
		if err := replaceMembership(ctx, tx, userID, ids, len(squadIDs) == 0); err != nil {
			return err
		}
		if err := w.queue.EnqueueMembership(ctx, tx, userID); err != nil {
			return fmt.Errorf("enqueue membership reconciliation: %w", err)
		}
		return nil
	})
	if err != nil {
		for _, cause := range []error{ErrMembershipUserNotFound, ErrMembershipSquadNotFound, context.Canceled, context.DeadlineExceeded} {
			if errors.Is(err, cause) {
				return nil, cause
			}
		}
		return nil, membershipWriteError{cause: err}
	}
	return ids, nil
}

func replaceMembership(ctx context.Context, tx pgx.Tx, userID uuid.UUID, squadIDs []uuid.UUID, fallback bool) error {
	if err := lockMembershipUser(ctx, sqlcgen.New(tx), userID); err != nil {
		return err
	}
	return replaceLockedMembership(ctx, tx, userID, squadIDs, fallback)
}

func lockMembershipUser(ctx context.Context, q *sqlcgen.Queries, userID uuid.UUID) error {
	_, err := q.LockMembershipUser(ctx, userID)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrMembershipUserNotFound
	}
	if err != nil {
		return fmt.Errorf("lock membership user: %w", err)
	}
	return nil
}

func replaceLockedMembership(ctx context.Context, tx pgx.Tx, userID uuid.UUID, squadIDs []uuid.UUID, fallback bool) error {
	if fallback {
		if err := contract.EnsureAllSquad(ctx, tx); err != nil {
			return fmt.Errorf("restore fallback membership: %w", err)
		}
	}
	q := sqlcgen.New(tx)
	found, err := q.CountMembershipSquads(ctx, squadIDs)
	if err != nil {
		return fmt.Errorf("validate membership squads: %w", err)
	}
	if found != int64(len(squadIDs)) {
		return ErrMembershipSquadNotFound
	}

	if err := q.ClearMembership(ctx, userID); err != nil {
		return fmt.Errorf("clear membership: %w", err)
	}
	if err := q.InsertMembership(ctx, sqlcgen.InsertMembershipParams{UserID: userID, SquadIds: squadIDs}); err != nil {
		return fmt.Errorf("insert membership: %w", err)
	}
	return nil
}

// HWIDWriter owns the API role's subscription device enrollment and touch.
type HWIDWriter struct {
	db membershipDB
}

func NewHWIDWriter(db membershipDB) *HWIDWriter {
	return &HWIDWriter{db: db}
}

// Authorize rechecks the current token even when the request has no valid HWID.
func (w *HWIDWriter) Authorize(
	ctx context.Context, userID uuid.UUID, tokenSHA256, hwid, clientFamily string, systemMax int,
) (contract.HWIDCheck, error) {
	if userID == uuid.Nil || !validHWIDTokenHash(tokenSHA256) {
		return contract.HWIDCheck{}, ErrHWIDUnauthorized
	}
	if systemMax < 1 {
		return contract.HWIDCheck{}, ErrHWIDConfiguration
	}
	if !validSubscriptionHWID(hwid) {
		hwid = ""
	}
	var result contract.HWIDCheck
	err := pgx.BeginTxFunc(ctx, w.db, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
		var err error
		result, err = writeHWID(ctx, sqlcgen.New(tx), userID, tokenSHA256, hwid, clientFamily, systemMax, false)
		return err
	})
	if err != nil {
		return contract.HWIDCheck{}, safeHWIDError(err)
	}
	return result, nil
}

// ReplayHWIDEnrollment uses the journal's transaction. Authorization is
// checked again so stale journal events cannot enroll devices for closed access.
func ReplayHWIDEnrollment(
	ctx context.Context, tx pgx.Tx, userID uuid.UUID, tokenSHA256, hwid, clientFamily string, systemMax int,
) error {
	if userID == uuid.Nil || !validHWIDTokenHash(tokenSHA256) || !validSubscriptionHWID(hwid) {
		return nil
	}
	if systemMax < 1 {
		return ErrHWIDConfiguration
	}
	_, err := writeHWID(ctx, sqlcgen.New(tx), userID, tokenSHA256, hwid, clientFamily, systemMax, true)
	if errors.Is(err, ErrHWIDUnauthorized) {
		return nil
	}
	return safeHWIDError(err)
}

func safeHWIDError(err error) error {
	if err == nil {
		return nil
	}
	for _, cause := range []error{ErrHWIDUnauthorized, context.Canceled, context.DeadlineExceeded} {
		if errors.Is(err, cause) {
			return cause
		}
	}
	// Driver errors may include SQL parameters or device identifiers in DETAIL.
	return ErrHWIDStorage
}

func writeHWID(
	ctx context.Context, q *sqlcgen.Queries, userID uuid.UUID, tokenSHA256, hwid, clientFamily string,
	systemMax int, requireOpen bool,
) (contract.HWIDCheck, error) {
	if hwid != "" {
		if err := q.LockHWIDDevices(ctx, userID.String()); err != nil {
			return contract.HWIDCheck{}, fmt.Errorf("serialize HWID registration: %w", err)
		}
	}
	if _, err := q.LockHWIDSubject(ctx, sqlcgen.LockHWIDSubjectParams{UserID: userID, TokenHash: tokenSHA256}); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return contract.HWIDCheck{}, ErrHWIDUnauthorized
		}
		return contract.HWIDCheck{}, fmt.Errorf("check current subscription token: %w", err)
	}
	policy, err := q.HWIDPolicy(ctx, userID)
	if err != nil {
		return contract.HWIDCheck{}, fmt.Errorf("read HWID device policy: %w", err)
	}
	limit := effectiveHWIDLimit(policy.HwidDeviceLimit, policy.SquadHwidLimit)
	if hwid == "" || (requireOpen && !policy.SubscriptionOpen) {
		return contract.HWIDCheck{Status: "disabled", Limit: limit}, nil
	}
	return updateHWIDDevice(ctx, q, userID, hwid, clientFamily, limit, systemMax)
}

func updateHWIDDevice(
	ctx context.Context, q *sqlcgen.Queries, userID uuid.UUID, hwid, clientFamily string, limit *int32, systemMax int,
) (contract.HWIDCheck, error) {
	result := contract.HWIDCheck{Status: "allowed", Limit: limit}
	touched, err := q.TouchHWIDDevice(ctx, sqlcgen.TouchHWIDDeviceParams{
		UserID: userID, Hwid: hwid, ClientFamily: clientFamily,
	})
	if err != nil {
		return result, fmt.Errorf("touch HWID device: %w", err)
	}
	result.Touched = touched > 0
	if result.Touched && limit == nil {
		return result, nil
	}

	count, err := q.CountHWIDDevices(ctx, userID)
	if err != nil {
		return result, fmt.Errorf("count HWID devices: %w", err)
	}
	if touched == 0 {
		ceiling := systemMax
		if limit != nil {
			ceiling = min(ceiling, int(*limit))
		}
		switch {
		case count < int64(ceiling):
			if err := q.RegisterHWIDDevice(ctx, sqlcgen.RegisterHWIDDeviceParams{
				UserID: userID, Hwid: hwid, ClientFamily: clientFamily,
			}); err != nil {
				return result, fmt.Errorf("register HWID device: %w", err)
			}
			count++
		case limit != nil:
			result.Status = "denied"
		}
	}
	if limit != nil {
		result.Active = int(count)
	}
	return result, nil
}

// UserUpdateEffects inserts all downstream work through the same transaction
// as the user edit. The event contains identifiers and change names only.
type UserUpdateEffects interface {
	EnqueueUserUpdate(ctx context.Context, tx pgx.Tx, event UserUpdateEvent) error
}

type UserWriter struct {
	// Optional local publisher wakeup, configured before serving requests.
	OnAccessCommitted func()
	db                membershipDB
	effects           UserUpdateEffects
	clock             kernel.Clock
}

func NewUserWriter(db membershipDB, effects UserUpdateEffects, clock kernel.Clock) *UserWriter {
	return &UserWriter{db: db, effects: effects, clock: clock}
}

func (w *UserWriter) withReadOnlyTx(ctx context.Context, fn func(*sqlcgen.Queries) error) error {
	err := pgx.BeginTxFunc(ctx, w.db, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		return fn(sqlcgen.New(tx))
	})
	if err != nil {
		return fmt.Errorf("read near-limit snapshot: %w", err)
	}
	return nil
}

// UpdateUser edits an undeleted user and returns the public projection of the
// committed row. It serializes with the membership writer for the same user.
func (w *UserWriter) UpdateUser(ctx context.Context, userID uuid.UUID, in UpdateUserInput) (User, error) {
	if in.RoutingPreset.Set && in.RoutingPreset.Value != nil &&
		in.CustomRoutingPresetID.Set && in.CustomRoutingPresetID.Value != nil {
		return User{}, ErrUserUpdatePresetConflict
	}
	var result User
	err := pgx.BeginTxFunc(ctx, w.db, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
		var err error
		result, err = w.updateUser(ctx, tx, userID, in)
		return err
	})
	if err == nil {
		if w.OnAccessCommitted != nil && (in.TrafficLimitGb.Set || in.ExpireAt.Set || in.Status != nil) {
			w.OnAccessCommitted()
		}
		return result, nil
	}
	for _, cause := range []error{
		ErrMembershipUserNotFound, ErrUserRoutingPresetNotFound, ErrUserUpdateOutOfRange, ErrMembershipSquadNotFound,
		ErrMembershipDuplicate, ErrUserUpdateEffectsMissing, context.Canceled, context.DeadlineExceeded,
	} {
		if errors.Is(err, cause) {
			return User{}, cause
		}
	}
	return User{}, userUpdateError{cause: err}
}

func (w *UserWriter) updateUser(ctx context.Context, tx pgx.Tx, userID uuid.UUID, in UpdateUserInput) (User, error) {
	if err := contract.LockMembership(ctx, tx, userID); err != nil {
		return User{}, fmt.Errorf("serialize user edit: %w", err)
	}
	q := sqlcgen.New(tx)
	if err := lockMembershipUser(ctx, q, userID); err != nil {
		return User{}, err
	}
	if in.CustomRoutingPresetID.Set && in.CustomRoutingPresetID.Value != nil {
		presetID := *in.CustomRoutingPresetID.Value
		found, err := routing.NewPresets(tx).Names(ctx, []uuid.UUID{presetID})
		if err != nil {
			return User{}, fmt.Errorf("read user routing preset: %w", err)
		}
		if _, exists := found[presetID]; !exists {
			return User{}, ErrUserRoutingPresetNotFound
		}
	}

	s := DBStore{queries: q}
	rows, err := s.where(ctx, Where{ID: &userID})
	if err != nil {
		return User{}, err
	}
	if len(rows) == 0 {
		return User{}, ErrMembershipUserNotFound
	}
	traffic, err := userUpdateTraffic(ctx, tx, userID)
	if err != nil {
		return User{}, err
	}
	var used int64
	if traffic != nil {
		used = traffic.UsedBytes
	}
	now := w.clock.Now().UTC().Truncate(time.Millisecond)
	row, event, err := in.apply(rows[0], used, now)
	if err != nil {
		return User{}, err
	}
	if err := persistUserEdit(ctx, tx, row, in, event, now); err != nil {
		return User{}, err
	}

	if len(event.Changes) > 0 {
		if w.effects == nil {
			return User{}, ErrUserUpdateEffectsMissing
		}
		if err := w.effects.EnqueueUserUpdate(ctx, tx, event); err != nil {
			return User{}, fmt.Errorf("enqueue user update effects: %w", err)
		}
	}
	return userEditResult(ctx, tx, &s, userID)
}

func userUpdateTraffic(ctx context.Context, tx pgx.Tx, userID uuid.UUID) (*metering.Traffic, error) {
	rows, err := metering.NewTraffic(tx).Of(ctx, []uuid.UUID{userID})
	if err != nil {
		return nil, fmt.Errorf("read traffic for user edit: %w", err)
	}
	traffic, observed := rows[userID]
	if !observed {
		return nil, nil
	}
	return &traffic, nil
}

func persistUserEdit(ctx context.Context, tx pgx.Tx, row Row, in UpdateUserInput, event UserUpdateEvent, now time.Time) error {
	// Prisma leaves updated_at alone for a nested-only membership write.
	scalarCount := len(event.Changes)
	if in.GroupIDs != nil {
		scalarCount--
	}
	if scalarCount > 0 {
		err := sqlcgen.New(tx).UpdateUserFields(ctx, sqlcgen.UpdateUserFieldsParams{
			UserID: row.ID, Status: row.Status, TrafficLimitBytes: row.TrafficLimitBytes,
			TrafficLimitStrategy: row.TrafficLimitStrategy, ExpireAt: row.ExpireAt,
			HwidDeviceLimit: row.HwidDeviceLimit, RoutingPreset: row.RoutingPreset,
			CustomRoutingPresetID: row.CustomRoutingPresetID, Description: row.Description,
			Tag: row.Tag, TelegramID: row.TelegramID, Email: row.Email,
			EnabledProtocols: row.EnabledProtocols, UpdatedAt: now, Changes: event.Changes,
		})
		if err != nil {
			var pgErr *pgconn.PgError
			if errors.As(err, &pgErr) && pgErr.Code == "23503" && pgErr.ConstraintName == "users_custom_routing_preset_id_fkey" {
				return ErrUserRoutingPresetNotFound
			}
			return fmt.Errorf("persist user fields: %w", err)
		}
	}
	if in.GroupIDs != nil {
		requested := *in.GroupIDs
		ids, err := normaliseMembership(requested)
		if err != nil {
			return err
		}
		if len(requested) > 0 {
			// Prisma inserts the requested order. Use the shared validation and
			// All fallback while retaining that order on this entry point.
			ids = requested
		}
		return replaceLockedMembership(ctx, tx, row.ID, ids, len(requested) == 0)
	}
	return nil
}

func userEditResult(ctx context.Context, tx pgx.Tx, s *DBStore, userID uuid.UUID) (User, error) {
	rows, err := s.where(ctx, Where{ID: &userID})
	if err != nil {
		return User{}, err
	}
	if len(rows) == 0 {
		return User{}, ErrMembershipUserNotFound
	}
	groups, err := s.groups(ctx, []uuid.UUID{userID})
	if err != nil {
		return User{}, err
	}
	// Traffic writes can commit independently of the user row lock. Read again
	// for the returned projection, as Fastify does in its update include.
	traffic, err := userUpdateTraffic(ctx, tx, userID)
	if err != nil {
		return User{}, err
	}
	var names map[uuid.UUID]string
	if traffic != nil && traffic.LastNodeID != nil {
		names, err = fleet.NewNodes(tx).UndeletedNames(ctx, []uuid.UUID{*traffic.LastNodeID})
		if err != nil {
			return User{}, fmt.Errorf("read user last node name: %w", err)
		}
	}
	return publicOf(rows[0], traffic, groups[userID], names), nil
}

var (
	// ErrSubscriptionTokenCollision means all three fresh-token attempts were rejected.
	ErrSubscriptionTokenCollision = errors.New("failed to rotate subscription token after retries")
	errRetrySubscriptionToken     = errors.New("subscription token unavailable")
	errSubscriptionWrite          = errors.New("update user subscription failed")
)

// RevokeSubscription stamps the current link while keeping its token and node credentials.
func (w *UserWriter) RevokeSubscription(ctx context.Context, userID uuid.UUID) (User, error) {
	return w.writeSubscription(ctx, userID, nil)
}

// RotateSubscription replaces the link and clears its revocation, without editing node credentials.
func (w *UserWriter) RotateSubscription(ctx context.Context, userID uuid.UUID) (User, error) {
	for range 3 {
		var random [32]byte
		_, _ = rand.Read(random[:])
		token := base64.RawURLEncoding.EncodeToString(random[:])
		result, err := w.writeSubscription(ctx, userID, &token)
		if !errors.Is(err, errRetrySubscriptionToken) {
			return result, err
		}
	}
	return User{}, ErrSubscriptionTokenCollision
}

func (w *UserWriter) writeSubscription(ctx context.Context, userID uuid.UUID, token *string) (User, error) {
	var result User
	err := pgx.BeginTxFunc(ctx, w.db, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
		if err := contract.LockMembership(ctx, tx, userID); err != nil {
			return fmt.Errorf("serialize subscription link edit: %w", err)
		}
		q := sqlcgen.New(tx)
		if err := lockMembershipUser(ctx, q, userID); err != nil {
			return err
		}
		if w.effects == nil {
			return ErrUserUpdateEffectsMissing
		}

		changes, err := saveSubscriptionLink(ctx, q, userID, token, w.clock.Now().UTC().Truncate(time.Millisecond))
		if err != nil {
			return err
		}
		if err := w.effects.EnqueueUserUpdate(ctx, tx, UserUpdateEvent{UserID: userID, Changes: changes}); err != nil {
			return fmt.Errorf("enqueue subscription update effects: %w", err)
		}
		result, err = userEditResult(ctx, tx, &DBStore{queries: q}, userID)
		return err
	})
	if err == nil {
		return result, nil
	}
	for _, cause := range []error{ErrMembershipUserNotFound, ErrUserUpdateEffectsMissing,
		errRetrySubscriptionToken, context.Canceled, context.DeadlineExceeded} {
		if errors.Is(err, cause) {
			return User{}, cause
		}
	}
	// PostgreSQL can include the assigned token in constraint details.
	// Keep it out of both the message and the returned error chain.
	return User{}, errSubscriptionWrite
}

func saveSubscriptionLink(ctx context.Context, q *sqlcgen.Queries, userID uuid.UUID, token *string, at time.Time) ([]string, error) {
	if token == nil {
		rows, err := q.RevokeUserSubscription(ctx, sqlcgen.RevokeUserSubscriptionParams{UserID: userID, UpdatedAt: at})
		if err != nil {
			return nil, fmt.Errorf("revoke subscription link: %w", err)
		}
		if rows != 1 {
			return nil, errSubscriptionWrite
		}
		return []string{"subRevokedAt"}, nil
	}
	rows, err := q.RotateUserSubscription(ctx, sqlcgen.RotateUserSubscriptionParams{
		UserID: userID, SubscriptionToken: *token, UpdatedAt: at,
	})
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "23505" && pgErr.ConstraintName == "users_subscription_token_key" {
		return nil, errRetrySubscriptionToken
	}
	if err != nil {
		return nil, fmt.Errorf("rotate subscription link: %w", err)
	}
	if rows == 0 {
		// The locked row already has this candidate token.
		return nil, errRetrySubscriptionToken
	}
	return []string{"subscriptionToken", "subRevokedAt"}, nil
}

// ResetTraffic resets the current window and, for a limited user, resumes access.
// The traffic, user status and downstream effects commit together.
func (w *UserWriter) ResetTraffic(ctx context.Context, userID uuid.UUID) (User, error) {
	var result User
	err := pgx.BeginTxFunc(ctx, w.db, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
		var err error
		result, err = w.resetTraffic(ctx, tx, userID)
		return err
	})
	if err == nil {
		if w.OnAccessCommitted != nil {
			w.OnAccessCommitted()
		}
		return result, nil
	}
	for _, cause := range []error{ErrMembershipUserNotFound, ErrUserUpdateEffectsMissing, context.Canceled, context.DeadlineExceeded} {
		if errors.Is(err, cause) {
			return User{}, cause
		}
	}
	return User{}, userUpdateError{cause: err}
}

func (w *UserWriter) resetTraffic(ctx context.Context, tx pgx.Tx, userID uuid.UUID) (User, error) {
	if err := contract.LockMembership(ctx, tx, userID); err != nil {
		return User{}, fmt.Errorf("serialize traffic reset: %w", err)
	}
	q := sqlcgen.New(tx)
	if err := lockMembershipUser(ctx, q, userID); err != nil {
		return User{}, err
	}
	if w.effects == nil {
		return User{}, ErrUserUpdateEffectsMissing
	}

	at := w.clock.Now().UTC().Truncate(time.Millisecond)
	previous, err := metering.ResetTraffic(ctx, tx, userID, at)
	if err != nil {
		return User{}, fmt.Errorf("reset user traffic: %w", err)
	}
	// Fastify reads the reset response before its asynchronous resume handler.
	// Keep that projection while committing the status and effects atomically.
	result, err := userEditResult(ctx, tx, &DBStore{queries: q}, userID)
	if err != nil {
		return User{}, err
	}
	event := UserUpdateEvent{UserID: userID, TrafficResetPreviousBytes: &previous}
	resumed, err := q.ResumeUserAfterTrafficReset(ctx, sqlcgen.ResumeUserAfterTrafficResetParams{UserID: userID, UpdatedAt: at})
	if err != nil {
		return User{}, fmt.Errorf("restore limited user after traffic reset: %w", err)
	}
	if resumed == 1 {
		event.StatusChange = &UserStatusChange{From: "limited", To: "active"}
		event.ReconcileMembership = true
	}
	if err := w.effects.EnqueueUserUpdate(ctx, tx, event); err != nil {
		return User{}, fmt.Errorf("enqueue traffic reset effects: %w", err)
	}
	return result, nil
}

// ResetTrafficForSchedule processes one configured UTC slot. The count excludes
// users committed by another invocation or for an older pending window.
func (w *UserWriter) ResetTrafficForSchedule(ctx context.Context, strategy string, slot time.Time) (int, error) {
	if w.effects == nil {
		return 0, ErrUserUpdateEffectsMissing
	}
	count, err := resetwindow.Run(ctx, w.db, w.clock, strategy, slot, func(ctx context.Context, tx pgx.Tx, id uuid.UUID, username string, previous int64, resumed bool) error {
		event := UserUpdateEvent{UserID: id, Username: username, TrafficResetPreviousBytes: &previous}
		if resumed {
			event.StatusChange = &UserStatusChange{From: "limited", To: "active"}
			event.ReconcileMembership = true
		}
		if err := w.effects.EnqueueUserUpdate(ctx, tx, event); err != nil {
			return fmt.Errorf("queue scheduled reset: %w", err)
		}
		return nil
	})
	if err != nil {
		return count, fmt.Errorf("reset subscriber traffic schedule: %w", err)
	}
	return count, nil
}

// ListLimitCandidates returns hints only. Expiration also applies to users
// without any traffic row. A zero quota requires an existing traffic row.
func (w *UserWriter) ListLimitCandidates(ctx context.Context, at time.Time) ([]LimitCandidate, error) {
	var out []LimitCandidate
	err := pgx.BeginTxFunc(ctx, w.db, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		rows, err := sqlcgen.New(tx).LimitCandidates(ctx, at)
		if err != nil {
			return fmt.Errorf("list subscriber limit candidates: %w", err)
		}
		for _, x := range rows {
			if x.Expired {
				out = append(out, LimitCandidate{x.ID, x.Username, LimitExpired})
			}
			if x.Traffic {
				out = append(out, LimitCandidate{x.ID, x.Username, LimitTraffic})
			}
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("read subscriber limits: %w", err)
	}
	return out, nil
}

// ApplyLimitCandidate rereads the predicate after the same lock used by
// ResetTraffic. Only the transaction that changes status enqueues its effects.
func (w *UserWriter) ApplyLimitCandidate(ctx context.Context, c LimitCandidate, at time.Time) (bool, error) {
	if c.Reason != LimitExpired && c.Reason != LimitTraffic {
		return false, errors.New("unknown subscription limit")
	}
	changed := false
	err := pgx.BeginTxFunc(ctx, w.db, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
		if err := contract.LockMembership(ctx, tx, c.ID); err != nil {
			return fmt.Errorf("serialize subscriber limit: %w", err)
		}
		q := sqlcgen.New(tx)
		u, err := q.LockLimitUser(ctx, c.ID)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("read current subscriber limit: %w", err)
		}
		if u.Status != "active" {
			return nil
		}
		if c.Reason == LimitExpired {
			if u.ExpireAt == nil || !u.ExpireAt.Before(at) {
				return nil
			}
		} else {
			if u.TrafficLimitBytes == nil {
				return nil
			}
			used, e := q.LockLimitTraffic(ctx, c.ID)
			if errors.Is(e, pgx.ErrNoRows) {
				return nil
			}
			if e != nil {
				return fmt.Errorf("read subscriber traffic: %w", e)
			}
			if used < *u.TrafficLimitBytes {
				return nil
			}
		}
		count, err := q.ApplyLimitStatus(ctx, sqlcgen.ApplyLimitStatusParams{ID: c.ID, Status: string(c.Reason), At: w.clock.Now()})
		if err != nil {
			return fmt.Errorf("apply subscriber limit: %w", err)
		}
		if count != 1 {
			return nil
		}
		if w.effects == nil {
			return ErrUserUpdateEffectsMissing
		}
		// Scheduled transitions emit status-changed; user.updated is an operator edit.
		if err := w.effects.EnqueueUserUpdate(ctx, tx, UserUpdateEvent{UserID: c.ID, Username: u.Username, StatusChange: &UserStatusChange{From: u.Status, To: string(c.Reason)}, ReconcileMembership: true}); err != nil {
			return fmt.Errorf("queue subscriber limit effects: %w", err)
		}
		changed = true
		return nil
	})
	if err != nil {
		return false, fmt.Errorf("commit subscriber limit: %w", err)
	}
	return changed, nil
}

// ReconcileOrphanUsers schedules current desired membership for recently
// disabled, limited, expired, or deleted users. It emits no lifecycle event.
func (w *UserWriter) ReconcileOrphanUsers(ctx context.Context, scheduledAt time.Time) (int, error) {
	if scheduledAt.IsZero() {
		return 0, errors.New("missing orphan reconciliation slot")
	}
	if w.effects == nil {
		return 0, ErrUserUpdateEffectsMissing
	}
	n, err := orphan.Run(ctx, w.db, w.clock.Now().UTC(), func(ctx context.Context, tx pgx.Tx, id uuid.UUID) error {
		if err := w.effects.EnqueueUserUpdate(ctx, tx, UserUpdateEvent{UserID: id, ReconcileMembership: true}); err != nil {
			return fmt.Errorf("schedule orphan check: %w", err)
		}
		return nil
	})
	if err != nil {
		return n, fmt.Errorf("reconcile orphan users: %w", err)
	}
	return n, nil
}

// ApplyObservationDisable performs the torrent policy transition in the
// caller's transaction. It shares the same user lock and lifecycle effect as
// scheduled limit transitions, so a retry cannot emit a duplicate event.
func (w *UserWriter) ApplyObservationDisable(ctx context.Context, tx pgx.Tx, id uuid.UUID) (bool, error) {
	if w.effects == nil {
		return false, ErrUserUpdateEffectsMissing
	}
	q := sqlcgen.New(tx)
	u, err := q.LockLimitUser(ctx, id)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("lock observation user: %w", err)
	}
	if u.Status != "active" {
		return false, nil
	}
	changed, err := q.DisableObservationUser(ctx, id)
	if err != nil {
		return false, fmt.Errorf("disable observation user: %w", err)
	}
	if changed != 1 {
		return false, nil
	}
	if err := w.effects.EnqueueUserUpdate(ctx, tx, UserUpdateEvent{UserID: id, Username: u.Username, StatusChange: &UserStatusChange{From: "active", To: "disabled"}, ReconcileMembership: true}); err != nil {
		return false, fmt.Errorf("queue observation disable: %w", err)
	}
	return true, nil
}
