package addressinventory

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/contract/addressinventory/sqlcgen"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
	wire "github.com/icecompany-tech/iceslab/packages/contract"
)

// MaxAge bounds how long a complete inventory can confirm an address.
const MaxAge = 2 * time.Minute

type Store struct{ q *sqlcgen.Queries }

func New(db sqlcgen.DBTX) *Store { return &Store{q: sqlcgen.New(db)} }

type Inventory struct {
	NodeID             string    `json:"nodeId" format:"uuid"`
	Status             string    `json:"status" enum:"ready,stale,unsupported,unknown"`
	ObservedAt         string    `json:"observedAt,omitempty" format:"date-time"`
	Generation         string    `json:"-"`
	Revision           string    `json:"-"`
	ExpectationVersion string    `json:"-"`
	Addresses          []Address `json:"addresses"`
}

type Address struct {
	ID           string `json:"id" format:"uuid"`
	Interface    string `json:"interface"`
	LocalIP      string `json:"localIp"`
	PrefixLength int    `json:"prefixLength"`
	Up           bool   `json:"up"`
	Kind         string `json:"kind" enum:"host,internal,tunnel,container,unknown"`
	PublicIP     string `json:"publicIp"`
	ExpectedIP   string `json:"expectedIp"`
	State        string `json:"state" enum:"confirmed,unverified,conflict,excluded"`
	Reason       string `json:"reason"`
}

func (s *Store) Candidates(ctx context.Context) ([]uuid.UUID, error) {
	ids, err := s.q.ListAddressInventoryNodes(ctx)
	if err != nil {
		return nil, fmt.Errorf("list address inventory targets: %w", err)
	}
	return ids, nil
}

// Begin reserves a fencing ticket before contacting the agent. A zero ticket
// means the node became ineligible between enumeration and dispatch.
func (s *Store) Begin(ctx context.Context, node uuid.UUID) (int64, error) {
	ticket, err := s.q.BeginAddressInventory(ctx, node)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, nil
	}
	if err != nil {
		return 0, fmt.Errorf("begin address inventory: %w", err)
	}
	return ticket, nil
}

// Save replaces a complete, validated mTLS snapshot in one statement. A fenced,
// duplicate or expired snapshot is a no-op. A transient failure can be cleared
// by identical evidence during its original lifetime.
func (s *Store) Save(ctx context.Context, node uuid.UUID, ticket int64, snapshot wire.AddressSnapshot, now time.Time) (bool, error) {
	generation, idErr := uuid.Parse(snapshot.Generation)
	revision, revErr := strconv.ParseUint(snapshot.Revision, 10, 64)
	observed, timeErr := time.Parse(time.RFC3339Nano, snapshot.ObservedAt)
	if snapshot.Schema != 1 || snapshot.NodeID != node.String() || node == uuid.Nil || ticket <= 0 ||
		idErr != nil || generation == uuid.Nil || generation.String() != snapshot.Generation ||
		revErr != nil || revision == 0 || strconv.FormatUint(revision, 10) != snapshot.Revision ||
		timeErr != nil || !fresh(observed, now) || snapshot.Addresses == nil || snapshot.Routes == nil {
		return false, nil
	}
	raw, err := json.Marshal(snapshot)
	if err != nil {
		return false, fmt.Errorf("encode address inventory: %w", err)
	}
	confirmed, err := json.Marshal(confirmedIPs(snapshot))
	if err != nil {
		return false, fmt.Errorf("encode confirmed address inventory: %w", err)
	}
	count, err := s.q.SaveAddressInventory(ctx, sqlcgen.SaveAddressInventoryParams{
		NodeID: node, Ticket: ticket, Generation: generation, Revision: snapshot.Revision,
		ObservedAt: observed, Snapshot: raw, ConfirmedIps: confirmed,
	})
	if err != nil {
		return false, fmt.Errorf("replace address inventory: %w", err)
	}
	return count == 1, nil
}

func (s *Store) MarkFailed(ctx context.Context, node uuid.UUID, ticket int64, needsNew bool) error {
	if err := s.q.MarkAddressInventoryFailed(ctx, sqlcgen.MarkAddressInventoryFailedParams{NodeID: node, Ticket: ticket, NeedsNew: needsNew}); err != nil {
		return fmt.Errorf("mark address inventory poll failed: %w", err)
	}
	return nil
}

func (s *Store) MarkUnsupported(ctx context.Context, node uuid.UUID, ticket int64) error {
	if err := s.q.MarkAddressInventoryUnsupported(ctx, sqlcgen.MarkAddressInventoryUnsupportedParams{NodeID: node, Ticket: ticket}); err != nil {
		return fmt.Errorf("mark address inventory unsupported: %w", err)
	}
	return nil
}

func (s *Store) Read(ctx context.Context, node uuid.UUID, now time.Time) (Inventory, bool, error) {
	row, err := s.q.ReadAddressInventory(ctx, node)
	if errors.Is(err, pgx.ErrNoRows) {
		return Inventory{}, false, nil
	}
	if err != nil {
		return Inventory{}, false, fmt.Errorf("load address inventory: %w", err)
	}
	return inventoryFromRow(node, now, row.Enabled, row.Unsupported, row.Failed, row.ExpectationVersion,
		row.Snapshot, row.Baseline, row.Expectations)
}

// ReadLocked reads the same fresh inventory as Read while retaining FOR SHARE
// locks on the node, inventory row and all expectation rows until tx ends.
// The decision timestamp is captured after the generated query has scanned the
// locked rows, so time spent waiting for the locks cannot make an expired row
// appear fresh. Callers use the returned snapshot inside that transaction;
// this function does not contact an agent or mutate any state.
func ReadLocked(ctx context.Context, tx pgx.Tx, node uuid.UUID) (Inventory, bool, error) {
	if tx == nil {
		return Inventory{}, false, errors.New("read locked address inventory: nil transaction")
	}
	row, err := sqlcgen.New(tx).ReadAddressInventoryLocked(ctx, node)
	now := time.Now().UTC()
	if errors.Is(err, pgx.ErrNoRows) {
		return Inventory{}, false, nil
	}
	if err != nil {
		return Inventory{}, false, fmt.Errorf("load locked address inventory: %w", err)
	}
	return inventoryFromRow(node, now, row.Enabled, row.Unsupported, row.Failed, row.ExpectationVersion,
		row.Snapshot, row.Baseline, row.Expectations)
}

func inventoryFromRow(node uuid.UUID, now time.Time, enabled, unsupported, failed bool, expectationVersion int64,
	snapshotRaw []byte, baseline, expectations string) (Inventory, bool, error) {
	out := Inventory{NodeID: node.String(), Status: "unknown", Addresses: []Address{}}
	if unsupported {
		out.Status = "unsupported"
	} else if len(snapshotRaw) != 0 {
		snapshot, expected, baseline, err := decode(snapshotRaw, expectations, baseline)
		if err != nil {
			return Inventory{}, false, err
		}
		out.Status = "ready"
		out.ObservedAt = snapshot.ObservedAt
		observed, err := time.Parse(time.RFC3339Nano, snapshot.ObservedAt)
		if failed || !enabled || err != nil || !fresh(observed, now) {
			out.Status = "stale"
		}
		if out.Status == "ready" {
			out.Generation = snapshot.Generation
			out.Revision = snapshot.Revision
			out.ExpectationVersion = strconv.FormatInt(expectationVersion, 10)
		}
		for _, a := range snapshot.Addresses {
			out.Addresses = append(out.Addresses, assess(a, expected[a.ID], baseline[a.ID], out.Status == "stale"))
		}
	}
	return out, true, nil
}

// ConfirmedPublicIPs returns each public NAT resource once across all live
// inventories. It reports evidence and grants no rights or leases.
func (s *Store) ConfirmedPublicIPs(ctx context.Context, now time.Time) ([]string, error) {
	rows, err := s.q.ReadFreshAddressInventories(ctx, sqlcgen.ReadFreshAddressInventoriesParams{Cutoff: now.Add(-MaxAge), Now: now})
	if err != nil {
		return nil, fmt.Errorf("load current address inventories: %w", err)
	}
	seen := make(map[string]bool)
	var unique []string
	for _, row := range rows {
		snapshot, expected, baseline, err := decode(row.Snapshot, row.Expectations, row.Baseline)
		if err != nil {
			return nil, err
		}
		for _, a := range snapshot.Addresses {
			r := wire.AssessAddress(a, cmp.Or(expected[a.ID], baseline[a.ID]))
			if r.State == "confirmed" && !seen[r.PublicIP] {
				seen[r.PublicIP] = true
				unique = append(unique, r.PublicIP)
			}
		}
	}
	slices.Sort(unique)
	return unique, nil
}

func decode(raw []byte, expectedJSON, baselineJSON string) (wire.AddressSnapshot, map[string]string, map[string]string, error) {
	var snapshot wire.AddressSnapshot
	if err := json.Unmarshal(raw, &snapshot); err != nil {
		return snapshot, nil, nil, fmt.Errorf("decode address inventory: %w", err)
	}
	var expected map[string]string
	if err := json.Unmarshal([]byte(expectedJSON), &expected); err != nil {
		return snapshot, nil, nil, fmt.Errorf("decode address expectations: %w", err)
	}
	var baseline map[string]string
	if err := json.Unmarshal([]byte(baselineJSON), &baseline); err != nil {
		return snapshot, nil, nil, fmt.Errorf("decode address baselines: %w", err)
	}
	return snapshot, expected, baseline, nil
}

func fresh(observed, now time.Time) bool {
	return observed.After(now.Add(-MaxAge)) && !observed.After(now)
}

func confirmedIPs(snapshot wire.AddressSnapshot) map[string]string {
	out := make(map[string]string)
	for _, a := range snapshot.Addresses {
		if r := wire.AssessAddress(a, ""); r.State == "confirmed" {
			out[a.ID] = r.PublicIP
		}
	}
	return out
}

func assess(a wire.AddressObservation, expected, baseline string, stale bool) Address {
	result := wire.AssessAddress(a, cmp.Or(expected, baseline))
	if expected == "" && result.Reason == "expected_ip_mismatch" {
		result.Reason = "observed_ip_changed"
	}
	if stale && result.State == "confirmed" {
		result.State, result.Reason = "unverified", "snapshot_stale"
	}
	return Address{
		ID: a.ID, Interface: a.Interface, LocalIP: a.LocalIP, PrefixLength: a.PrefixLength,
		Up: a.Up, Kind: a.Kind, ExpectedIP: expected, PublicIP: result.PublicIP,
		State: result.State, Reason: result.Reason,
	}
}

var ErrInvalidExpectationIP = errors.New("invalid expected public IP")
var ErrInventoryChanged = errors.New("address inventory or expectation changed")
var ErrAddressMissing = errors.New("address is not in the current node inventory")

type ExpectationChange struct {
	Node, Address, Generation uuid.UUID
	Revision                  string
	Version                   int64
	IP                        string
}

// ChangeExpectation uses the caller's transaction for both the mutation and its audit.
func ChangeExpectation(ctx context.Context, tx pgx.Tx, change ExpectationChange, clock kernel.Clock) (Inventory, error) {
	if !ValidExpectationIP(change.IP) {
		return Inventory{}, ErrInvalidExpectationIP
	}
	now := clock.Now()
	q := sqlcgen.New(tx)
	row, err := q.LockAddressExpectationInventory(ctx, sqlcgen.LockAddressExpectationInventoryParams{
		NodeID: change.Node, Generation: &change.Generation, Revision: change.Revision,
		ExpectationVersion: change.Version, Cutoff: now.Add(-MaxAge), Now: now,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return Inventory{}, ErrInventoryChanged
	}
	if err != nil {
		return Inventory{}, fmt.Errorf("lock address inventory: %w", err)
	}
	var snapshot wire.AddressSnapshot
	if err := json.Unmarshal(row.Snapshot, &snapshot); err != nil {
		return Inventory{}, fmt.Errorf("decode locked address inventory: %w", err)
	}
	now = clock.Now()
	observed, err := time.Parse(time.RFC3339Nano, snapshot.ObservedAt)
	if err != nil || !fresh(observed, now) {
		return Inventory{}, ErrInventoryChanged
	}
	addressIndex := slices.IndexFunc(snapshot.Addresses, func(a wire.AddressObservation) bool { return a.ID == change.Address.String() })
	if addressIndex < 0 || wire.AssessAddress(snapshot.Addresses[addressIndex], "").State == "excluded" {
		return Inventory{}, ErrAddressMissing
	}
	if change.IP == "" {
		err = q.ClearAddressExpectation(ctx, sqlcgen.ClearAddressExpectationParams{NodeID: change.Node, AddressID: change.Address})
	} else {
		err = q.SetAddressExpectation(ctx, sqlcgen.SetAddressExpectationParams{NodeID: change.Node, AddressID: change.Address, ExpectedIp: change.IP})
	}
	if err != nil {
		return Inventory{}, fmt.Errorf("write address expectation: %w", err)
	}
	if err := q.AdvanceAddressExpectationVersion(ctx, change.Node); err != nil {
		return Inventory{}, fmt.Errorf("advance address expectation version: %w", err)
	}
	inventory, exists, err := New(tx).Read(ctx, change.Node, now)
	if err != nil {
		return Inventory{}, err
	}
	if !exists || inventory.Status != "ready" {
		return Inventory{}, ErrInventoryChanged
	}
	return inventory, nil
}
