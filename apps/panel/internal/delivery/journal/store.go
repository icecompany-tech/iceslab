package journal

import (
	"bytes"
	"context"
	"fmt"
	"slices"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/journal/sqlcgen"
	subscribers "github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/contract"
)

// EnrollFunc rechecks the current bearer hash and HWID policy inside tx. A
// revoked token or exceeded ceiling consumes the event without enrolling it.
type EnrollFunc func(ctx context.Context, tx pgx.Tx, userID uuid.UUID, tokenHash, hwid, family string) error

// CheckSchema verifies the receiver can persist sequence gaps before serving sub.
func CheckSchema(ctx context.Context, pool *pgxpool.Pool) error {
	if err := sqlcgen.New(pool).CheckJournalSchema(ctx); err != nil {
		return fmt.Errorf("check subscription journal schema (run api-stand migrate): %w", err)
	}
	return nil
}

type store struct {
	pool   *pgxpool.Pool
	enroll EnrollFunc
}

func (s store) accept(ctx context.Context, b batch) error {
	err := pgx.BeginTxFunc(ctx, s.pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
		q := sqlcgen.New(tx)
		if err := q.OpenJournalStream(ctx, b.Stream); err != nil {
			return fmt.Errorf("open journal stream: %w", err)
		}
		through, err := q.LockJournalStream(ctx, b.Stream)
		if err != nil {
			return fmt.Errorf("lock journal stream: %w", err)
		}
		events := b.firstNew(through)
		if len(events) == 0 {
			return nil
		}
		if err := s.save(ctx, tx, q, events); err != nil {
			return err
		}
		if err := q.ConfirmJournalStream(ctx, sqlcgen.ConfirmJournalStreamParams{
			StreamID: b.Stream, LastSequence: events[len(events)-1].Sequence,
			// firstNew already excluded a committed prefix under the row lock.
			Skipped: events[0].Sequence - through - 1,
		}); err != nil {
			return fmt.Errorf("confirm journal stream: %w", err)
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("commit subscription journal: %w", err)
	}
	return nil
}

func (s store) save(ctx context.Context, tx pgx.Tx, q *sqlcgen.Queries, events []event) error {
	ids := make([]uuid.UUID, 0, len(events))
	for _, e := range events {
		ids = append(ids, e.UserID)
	}
	active, err := subscribers.LockJournalSubjects(ctx, tx, ids)
	if err != nil {
		return fmt.Errorf("resolve journal recipients: %w", err)
	}
	live := make(map[uuid.UUID]bool, len(active))
	for _, id := range active {
		live[id] = true
	}
	var rows sqlcgen.RecordJournalFetchesParams
	var devices []event
	for _, e := range events {
		if !live[e.UserID] {
			continue
		}
		if e.Kind != "fetch" {
			devices = append(devices, e)
			continue
		}
		rows.UserIds = append(rows.UserIds, e.UserID)
		rows.SeenAt = append(rows.SeenAt, e.At)
		rows.Formats = append(rows.Formats, e.Format)
		rows.RequestIps = append(rows.RequestIps, e.IP)
		rows.HasAgents = append(rows.HasAgents, e.UserAgent != nil)
		ua := ""
		if e.UserAgent != nil {
			ua = *e.UserAgent
		}
		rows.UserAgents = append(rows.UserAgents, ua)
	}
	if len(rows.UserIds) > 0 {
		if err := q.RecordJournalFetches(ctx, rows); err != nil {
			return fmt.Errorf("record subscription fetches: %w", err)
		}
	}
	// Different edge processes can report two of the same users. All batches
	// take device locks in the same user order, preserving a user's fetch order.
	slices.SortStableFunc(devices, func(a, b event) int { return bytes.Compare(a.UserID[:], b.UserID[:]) })
	touches := make([]subscribers.JournalTouch, 0, len(devices))
	flush := func() error {
		err := subscribers.TouchJournalDevices(ctx, tx, touches)
		touches = touches[:0]
		if err != nil {
			return fmt.Errorf("apply observed touches: %w", err)
		}
		return nil
	}
	for _, e := range devices {
		switch e.Kind {
		case "touch":
			touches = append(touches, subscribers.JournalTouch{UserID: e.UserID, Hash: e.DeviceHash, Family: e.Family, At: e.At})
		case "enroll":
			if err := flush(); err != nil {
				return err
			}
			if s.enroll == nil {
				return fmt.Errorf("deferred device enrollment unavailable")
			}
			if err := s.enroll(ctx, tx, e.UserID, e.TokenHash, e.HWID, e.Family); err != nil {
				return fmt.Errorf("apply observed enrollment: %w", err)
			}
		}
	}
	return flush()
}
