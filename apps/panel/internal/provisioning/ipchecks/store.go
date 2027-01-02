package ipchecks

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/contract/addressinventory"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/ipchecks/sqlcgen"
)

type DBTX = sqlcgen.DBTX

type SourceRechecker interface {
	Recheck(context.Context, DBTX, VersionedDefinition, PathProof, time.Time) (SourceSnapshot, error)
}

type SourceRecheckerFunc func(context.Context, DBTX, VersionedDefinition, PathProof, time.Time) (SourceSnapshot, error)

func (f SourceRecheckerFunc) Recheck(ctx context.Context, db DBTX, def VersionedDefinition, path PathProof, now time.Time) (SourceSnapshot, error) {
	return f(ctx, db, def, path, now)
}

type Store struct {
	rechecker    SourceRechecker
	historyLimit int
}

var (
	ErrNotFound        = errors.New("ip check definition or run not found")
	ErrVersionConflict = errors.New("ip check definition version conflict")
	ErrRunConflict     = errors.New("ip check run ID conflict")
	ErrSourceSnapshot  = errors.New("ip check source snapshot is not fresh or does not match")
	ErrHistoryLimit    = errors.New("invalid ip check history limit")
)

func NewStore(rechecker SourceRechecker, historyLimit int) *Store {
	return &Store{rechecker: rechecker, historyLimit: historyLimit}
}

// PutDefinition appends an immutable version under a target-scoped CAS head.
// The caller owns the transaction and must commit it atomically with any
// operator action that published the definition.
func (s *Store) PutDefinition(ctx context.Context, tx pgx.Tx, def VersionedDefinition, expectedVersion int64) error {
	if tx == nil || expectedVersion < 0 {
		return ErrVersionConflict
	}
	if err := def.Validate(); err != nil {
		return err
	}
	queries := sqlcgen.New(tx)
	head, err := queries.GetCheckHead(ctx, sqlcgen.GetCheckHeadParams{CheckName: def.Check, NodeID: def.NodeID, AddressID: def.AddressID})
	if errors.Is(err, pgx.ErrNoRows) {
		if expectedVersion != 0 || def.Version != 1 {
			return ErrVersionConflict
		}
		if err := insertDefinition(ctx, queries, def); err != nil {
			if isUniqueViolation(err) {
				return ErrVersionConflict
			}
			return err
		}
		if err := queries.InsertCheckHead(ctx, sqlcgen.InsertCheckHeadParams{CheckName: def.Check, NodeID: def.NodeID, AddressID: def.AddressID, Version: def.Version, Digest: def.Digest}); err != nil {
			if isUniqueViolation(err) {
				return ErrVersionConflict
			}
			return fmt.Errorf("insert ip check head: %w", err)
		}
		return nil
	}
	if err != nil {
		return fmt.Errorf("lock ip check head: %w", err)
	}
	if head.Version != expectedVersion || def.Version != expectedVersion+1 {
		return ErrVersionConflict
	}
	if err := insertDefinition(ctx, queries, def); err != nil {
		return err
	}
	updated, err := queries.UpdateCheckHead(ctx, sqlcgen.UpdateCheckHeadParams{
		Version: def.Version, Digest: def.Digest, CheckName: def.Check, NodeID: def.NodeID,
		AddressID: def.AddressID, ExpectedVersion: expectedVersion,
	})
	if err != nil {
		return fmt.Errorf("update ip check head: %w", err)
	}
	if updated != 1 {
		return ErrVersionConflict
	}
	return nil
}

func LoadDefinition(ctx context.Context, db DBTX, ref CheckRef) (VersionedDefinition, error) {
	if ref.Check == "" || ref.NodeID == "" || ref.AddressID == "" || ref.Version <= 0 || ref.Digest == "" {
		return VersionedDefinition{}, ErrNotFound
	}
	row, err := sqlcgen.New(db).GetCheckDefinition(ctx, sqlcgen.GetCheckDefinitionParams{CheckName: ref.Check, NodeID: ref.NodeID, AddressID: ref.AddressID, Version: ref.Version})
	if errors.Is(err, pgx.ErrNoRows) {
		return VersionedDefinition{}, ErrNotFound
	}
	if err != nil {
		return VersionedDefinition{}, fmt.Errorf("load ip check definition: %w", err)
	}
	versioned, err := decodeDefinition(row.CheckName, row.NodeID, row.AddressID, row.Digest, row.Version, row.SchemaVersion, row.Mode, row.SourceIp, row.ExpectedPublicIp, row.RouteID, row.DnsRouteID, row.TimeoutNanos, row.TtlNanos, row.Params)
	if err != nil {
		return VersionedDefinition{}, err
	}
	if err := versioned.Validate(); err != nil {
		return VersionedDefinition{}, err
	}
	if versioned.Ref() != ref {
		return VersionedDefinition{}, ErrVersionConflict
	}
	return versioned, nil
}

// ListDefinitions returns the newest definitions for one exact node/address/check target.
// The SQL query enforces the maximum of twenty rows; callers cannot widen it.
func ListDefinitions(ctx context.Context, db DBTX, node, address, check string) ([]VersionedDefinition, error) {
	if db == nil || node == "" || address == "" || check == "" {
		return nil, ErrInvalidDefinition
	}
	rows, err := sqlcgen.New(db).ListCheckDefinitions(ctx, sqlcgen.ListCheckDefinitionsParams{
		CheckName: check, NodeID: node, AddressID: address,
	})
	if err != nil {
		return nil, fmt.Errorf("list ip check definitions: %w", err)
	}
	definitions := make([]VersionedDefinition, 0, len(rows))
	for _, row := range rows {
		definition, decodeErr := decodeDefinition(row.CheckName, row.NodeID, row.AddressID, row.Digest, row.Version, row.SchemaVersion, row.Mode, row.SourceIp, row.ExpectedPublicIp, row.RouteID, row.DnsRouteID, row.TimeoutNanos, row.TtlNanos, row.Params)
		if decodeErr != nil {
			return nil, decodeErr
		}
		if validateErr := definition.Validate(); validateErr != nil {
			return nil, validateErr
		}
		definitions = append(definitions, definition)
	}
	return definitions, nil
}

// RunSummary is an immutable observation, never an authorization decision.
// The operator must not receive raw output, identity or network evidence.
type RunSummary struct {
	Status                Status
	ObservedAt, ExpiresAt time.Time
	Duration              time.Duration
}

func LastObservedRuns(ctx context.Context, db DBTX, node, address, check string) (map[CheckRef]RunSummary, error) {
	if db == nil || node == "" || address == "" || check == "" {
		return nil, ErrInvalidDefinition
	}
	rows, err := sqlcgen.New(db).LastObservedRuns(ctx, sqlcgen.LastObservedRunsParams{
		CheckName: check, NodeID: node, AddressID: address,
	})
	if err != nil {
		return nil, fmt.Errorf("read ip check observations: %w", err)
	}
	out := make(map[CheckRef]RunSummary, len(rows))
	for _, row := range rows {
		ref := CheckRef{Check: check, NodeID: node, AddressID: address, Version: row.CheckVersion, Digest: row.CheckDigest}
		if row.ObservedAt.IsZero() || row.ExpiresAt.IsZero() || row.StartedAt.IsZero() || row.FinishedAt.Before(row.StartedAt) {
			// A malformed run has no displayable timing. Do not replace
			// it with an earlier success.
			continue
		}
		out[ref] = RunSummary{Status: Status(row.Status), ObservedAt: row.ObservedAt.UTC(), ExpiresAt: row.ExpiresAt.UTC(), Duration: row.FinishedAt.Sub(row.StartedAt)}
	}
	return out, nil
}

func decodeDefinition(check, node, address, digest string, version int64, schema int32, mode, sourceIP, expectedPublicIP, routeID, dnsRouteID string, timeoutNanos, ttlNanos int64, rawParams []byte) (VersionedDefinition, error) {
	var params []Parameter
	if err := json.Unmarshal(rawParams, &params); err != nil {
		return VersionedDefinition{}, fmt.Errorf("decode ip check parameters: %w", err)
	}
	return VersionedDefinition{Definition: Definition{
		Schema: int(schema), Check: check, Version: version, Mode: mode,
		NodeID: node, AddressID: address, SourceIP: sourceIP, ExpectedPublicIP: expectedPublicIP,
		RouteID: routeID, DNSRouteID: dnsRouteID, Timeout: time.Duration(timeoutNanos), TTL: time.Duration(ttlNanos), Params: params,
	}, Digest: digest}, nil
}

// SaveRun requires the stored immutable definition, a trusted source
// recheck, and a fresh snapshot before persisting even an unknown result.
// Stale/unknown rows are retained for audit but never become FreshPass.
func (s *Store) SaveRun(ctx context.Context, tx pgx.Tx, run Run, now time.Time) (Assessment, error) {
	if tx == nil || s == nil || s.rechecker == nil || s.historyLimit <= 0 || now.IsZero() {
		return Assessment{}, ErrInvalidEvidence
	}
	started := time.Now()
	stored, err := LoadDefinition(ctx, tx, run.Definition.Ref())
	if err != nil {
		return Assessment{}, err
	}
	if err := run.Definition.Validate(); err != nil {
		return Assessment{}, err
	}
	if run.Definition.Ref() != stored.Ref() {
		return Assessment{}, ErrVersionConflict
	}
	snapshot, err := s.rechecker.Recheck(ctx, tx, stored, run.Evidence.Path, now)
	if err != nil {
		return Assessment{}, fmt.Errorf("recheck ip source: %w", err)
	}
	if err := snapshot.validate(stored, run.Evidence.Path, now); err != nil {
		return Assessment{}, err
	}
	startFence := run.Evidence.Inventory
	if startFence.Generation != snapshot.Generation || startFence.Revision != snapshot.Revision ||
		startFence.ExpectationVersion == "" || startFence.ExpectationVersion != snapshot.ExpectationVersion {
		return Assessment{}, ErrSourceSnapshot
	}
	// Serialize with definition publication. An old runner can still have a
	// valid immutable definition, but it may not publish after a replacement.
	queries := sqlcgen.New(tx)
	head, err := queries.GetCheckHead(ctx, sqlcgen.GetCheckHeadParams{CheckName: stored.Check, NodeID: stored.NodeID, AddressID: stored.AddressID})
	if errors.Is(err, pgx.ErrNoRows) {
		return Assessment{}, ErrVersionConflict
	}
	if err != nil {
		return Assessment{}, fmt.Errorf("lock run definition: %w", err)
	}
	if head.Version != stored.Version || head.Digest != stored.Digest {
		return Assessment{}, ErrVersionConflict
	}
	// Preserve the caller's clock epoch, but include the monotonic time spent
	// acquiring source and definition locks. A blocked write cannot extend TTL.
	now = now.Add(time.Since(started))
	if err := snapshot.validate(stored, run.Evidence.Path, now); err != nil {
		return Assessment{}, err
	}
	run.Definition = stored
	run.Now = now
	assessment, err := Assess(run)
	if err != nil {
		return Assessment{}, err
	}
	sourceIP, err := parseCanonicalIP(snapshot.SourceIP)
	if err != nil {
		return Assessment{}, err
	}
	publicIP, err := parseCanonicalIP(snapshot.PublicIP)
	if err != nil {
		return Assessment{}, err
	}
	rows, err := queries.InsertCheckRun(ctx, sqlcgen.InsertCheckRunParams{
		RunID: run.Result.RunID, CheckName: stored.Check, NodeID: stored.NodeID, AddressID: stored.AddressID,
		CheckVersion: stored.Version, CheckDigest: stored.Digest, Status: string(assessment.Status), Reason: string(assessment.Reason), Value: assessment.Value,
		ObserverID: assessment.ObserverID, RouteID: assessment.RouteID, SourceIp: sourceIP, ObservedPublicIp: publicIP,
		ObservedAt: assessment.ObservedAt, ExpiresAt: assessment.ExpiresAt, StartedAt: run.Result.StartedAt, FinishedAt: run.Result.FinishedAt,
		SourceGeneration: snapshot.Generation, SourceRevision: snapshot.Revision, SourceExpectationVersion: snapshot.ExpectationVersion,
	})
	if err != nil {
		return Assessment{}, fmt.Errorf("insert ip check run: %w", err)
	}
	if rows == 0 {
		existing, getErr := queries.GetCheckRun(ctx, run.Result.RunID)
		if errors.Is(getErr, pgx.ErrNoRows) {
			return Assessment{}, ErrRunConflict
		}
		if getErr != nil {
			return Assessment{}, fmt.Errorf("read duplicate ip check run: %w", getErr)
		}
		if !sameRun(existing, stored, assessment, run, snapshot) {
			return Assessment{}, ErrRunConflict
		}
		return assessment, nil
	}
	if err := queries.PruneCheckRuns(ctx, sqlcgen.PruneCheckRunsParams{CheckName: stored.Check, NodeID: stored.NodeID, AddressID: stored.AddressID, Keep: int32(s.historyLimit)}); err != nil {
		return Assessment{}, fmt.Errorf("prune ip check history: %w", err)
	}
	return assessment, nil
}

func insertDefinition(ctx context.Context, queries *sqlcgen.Queries, def VersionedDefinition) error {
	params, err := json.Marshal(def.Params)
	if err != nil {
		return fmt.Errorf("encode ip check parameters: %w", err)
	}
	sourceIP, err := parseCanonicalIP(def.SourceIP)
	if err != nil {
		return err
	}
	if def.ExpectedPublicIP != "" {
		if _, err := parseCanonicalIP(def.ExpectedPublicIP); err != nil {
			return err
		}
	}
	if err := queries.InsertCheckDefinition(ctx, sqlcgen.InsertCheckDefinitionParams{
		CheckName: def.Check, NodeID: def.NodeID, AddressID: def.AddressID, Version: def.Version, Digest: def.Digest,
		SchemaVersion: int32(def.Schema), Mode: def.Mode, SourceIp: sourceIP, ExpectedPublicIp: def.ExpectedPublicIP,
		RouteID: def.RouteID, DnsRouteID: def.DNSRouteID, TimeoutNanos: def.Timeout.Nanoseconds(), TtlNanos: def.TTL.Nanoseconds(), Params: params,
	}); err != nil {
		return fmt.Errorf("insert ip check definition: %w", err)
	}
	return nil
}

func isUniqueViolation(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "23505"
}

func sameRun(row sqlcgen.GetCheckRunRow, def VersionedDefinition, assessment Assessment, run Run, snapshot SourceSnapshot) bool {
	return row.CheckName == def.Check && row.NodeID == def.NodeID && row.AddressID == def.AddressID &&
		row.CheckVersion == def.Version && row.CheckDigest == def.Digest && row.Status == string(assessment.Status) &&
		row.Reason == string(assessment.Reason) && row.Value == assessment.Value && row.ObserverID == assessment.ObserverID &&
		row.RouteID == assessment.RouteID && row.SourceIp == snapshot.SourceIP && row.ObservedPublicIp == snapshot.PublicIP &&
		row.ObservedAt.Equal(assessment.ObservedAt.Truncate(time.Microsecond)) && row.ExpiresAt.Equal(assessment.ExpiresAt.Truncate(time.Microsecond)) &&
		row.StartedAt.Equal(run.Result.StartedAt.Truncate(time.Microsecond)) && row.FinishedAt.Equal(run.Result.FinishedAt.Truncate(time.Microsecond)) &&
		row.SourceGeneration == snapshot.Generation && row.SourceRevision == snapshot.Revision && row.SourceExpectationVersion == snapshot.ExpectationVersion
}

// InventoryFence is captured by the trusted scheduler before an observation.
// It must never be built from script output. Keep the inventory row locked
// until SaveRun and its caller commit, in the same order as definition writes.
type InventoryFence struct {
	Generation         string
	Revision           string
	ExpectationVersion string
}

func (f InventoryFence) Recheck(ctx context.Context, db DBTX, def VersionedDefinition, path PathProof, now time.Time) (SourceSnapshot, error) {
	tx, ok := db.(pgx.Tx)
	node, err := uuid.Parse(def.NodeID)
	if !ok || tx == nil || err != nil || node == uuid.Nil || node.String() != def.NodeID || f.Generation == "" || f.Revision == "" || f.ExpectationVersion == "" {
		return SourceSnapshot{}, ErrSourceSnapshot
	}
	inv, found, err := addressinventory.ReadLocked(ctx, tx, node)
	if err != nil {
		return SourceSnapshot{}, fmt.Errorf("lock check inventory: %w", err)
	}
	if !found || inv.NodeID != def.NodeID || inv.Status != "ready" || inv.Generation != f.Generation || inv.Revision != f.Revision || inv.ExpectationVersion != f.ExpectationVersion {
		return SourceSnapshot{}, ErrSourceSnapshot
	}
	observed, err := time.Parse(time.RFC3339Nano, inv.ObservedAt)
	if err != nil {
		return SourceSnapshot{}, ErrSourceSnapshot
	}
	for _, addr := range inv.Addresses {
		if addr.ID != def.AddressID {
			continue
		}
		if !addr.Up || addr.State != "confirmed" || addr.LocalIP != def.SourceIP || addr.PublicIP != def.ExpectedPublicIP {
			return SourceSnapshot{}, ErrSourceSnapshot
		}
		snapshot := SourceSnapshot{Ref: def.Ref(), NodeID: inv.NodeID, AddressID: addr.ID, SourceIP: addr.LocalIP, PublicIP: addr.PublicIP,
			RouteID: def.RouteID, DNSRouteID: def.DNSRouteID, Generation: inv.Generation, Revision: inv.Revision, ExpectationVersion: inv.ExpectationVersion, ObservedAt: observed}
		if err := snapshot.validate(def, path, now); err != nil {
			return SourceSnapshot{}, err
		}
		return snapshot, nil
	}
	return SourceSnapshot{}, ErrSourceSnapshot
}

// CurrentAssessment rechecks the source and current version in the caller's
// transaction. It returns the newest observation, even when it failed. Apply
// the published requirement before allocating and keep the locks until commit.
func (s *Store) CurrentAssessment(ctx context.Context, tx pgx.Tx, ref CheckRef, now time.Time) (Assessment, error) {
	if s == nil || s.rechecker == nil || tx == nil || now.IsZero() {
		return Assessment{}, ErrInvalidEvidence
	}
	started := time.Now()
	def, err := LoadDefinition(ctx, tx, ref)
	if err != nil {
		return Assessment{}, err
	}
	path := PathProof{RouteID: def.RouteID, DNSRouteID: def.DNSRouteID, SourceIP: def.SourceIP, ObservedPublicIP: def.ExpectedPublicIP}
	snapshot, err := s.rechecker.Recheck(ctx, tx, def, path, now)
	if err != nil {
		return Assessment{}, fmt.Errorf("recheck current address: %w", err)
	}
	q := sqlcgen.New(tx)
	head, err := q.GetCheckHead(ctx, sqlcgen.GetCheckHeadParams{CheckName: ref.Check, NodeID: ref.NodeID, AddressID: ref.AddressID})
	if errors.Is(err, pgx.ErrNoRows) {
		return Assessment{}, ErrNotFound
	}
	if err != nil {
		return Assessment{}, fmt.Errorf("lock current check: %w", err)
	}
	if head.Version != ref.Version || head.Digest != ref.Digest {
		return Assessment{}, ErrVersionConflict
	}
	row, err := q.LatestHeadRun(ctx, sqlcgen.LatestHeadRunParams{CheckName: ref.Check, NodeID: ref.NodeID, AddressID: ref.AddressID, CheckVersion: ref.Version})
	if errors.Is(err, pgx.ErrNoRows) {
		return Assessment{}, ErrNotFound
	}
	if err != nil {
		return Assessment{}, fmt.Errorf("load latest check run: %w", err)
	}
	now = now.Add(time.Since(started))
	if err := snapshot.validate(def, path, now); err != nil {
		return Assessment{}, err
	}
	if row.CheckDigest != ref.Digest || row.RouteID != snapshot.RouteID || row.SourceGeneration != snapshot.Generation ||
		row.SourceExpectationVersion != snapshot.ExpectationVersion || row.SourceRevision != snapshot.Revision || row.SourceIp != snapshot.SourceIP || row.ObservedPublicIp != snapshot.PublicIP {
		return Assessment{}, ErrSourceSnapshot
	}
	result := Assessment{RunID: row.RunID, Ref: ref, Status: Status(row.Status), Reason: ReasonCode(row.Reason),
		ObserverID: row.ObserverID, RouteID: row.RouteID, SourceIP: row.SourceIp, ObservedPublicIP: row.ObservedPublicIp,
		ObservedAt: row.ObservedAt.UTC(), ExpiresAt: row.ExpiresAt.UTC()}
	if result.ObservedAt.IsZero() || result.ObservedAt.After(now) {
		return Assessment{}, ErrInvalidEvidence
	}
	if !now.Before(result.ExpiresAt) {
		result.Status, result.Reason = StatusStale, ReasonExpired
	}
	return result, nil
}
