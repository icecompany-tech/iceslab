package awgdevices

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/awgprofile"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	catalog "github.com/icecompany-tech/iceslab/apps/panel/internal/catalog/contract"
	fleet "github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/contract"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/awgdevices/sqlcgen"
	access "github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/contract"
	subscribers "github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/contract/sqlcgen"
	wire "github.com/icecompany-tech/iceslab/packages/contract"
)

var (
	ErrInvalid  = errors.New("invalid AWG device reservation")
	ErrConflict = errors.New("AWG device reservation conflicts")
)

// Identity scopes operations to the exact device, owner, and profile.
type Identity struct {
	DeviceID  uuid.UUID
	OwnerID   uuid.UUID
	ProfileID uuid.UUID
}

// Reservation holds device-supplied public material and the proposed IPv4 peer address.
type Reservation struct {
	Identity
	PublicKey string
	PSKSHA256 string
	PeerIP    netip.Addr
}

// Device is the stored reservation and the revision used by Revoke.
type Device struct {
	Reservation
	Revision int64
	Revoked  bool
}

// Snapshot is a consistent view of an owner/profile reservation set. It grants
// no access. Delivery requires fresh authorization and confirmation from the
// applicable agent. Version includes
// changes to revoked devices. Devices contains only active reservations.
type Snapshot struct {
	Version int64
	Devices []Device
}

// ResolvePeerTarget discovers a single acknowledged entry in the caller's
// repeatable-read snapshot. It authorizes neither an exit nor a GRE pair.
// New routes must never inherit the weaker continuity exception used by the
// withdrawal worker while a neighboring device is being removed.
func ResolvePeerTarget(ctx context.Context, tx pgx.Tx, id Identity) (PeerRef, error) {
	ref, err := peerTarget(ctx, tx, id)
	if err != nil {
		return PeerRef{}, err
	}
	if _, err := checkPeerReceipt(ctx, tx, ref, time.Time{}); err != nil {
		return PeerRef{}, err
	}
	return ref, nil
}

// Competing receipts, including a pending move or an unacknowledged
// withdrawal, are ambiguous. A caller cannot select the preferred one.
func peerTarget(ctx context.Context, tx pgx.Tx, id Identity) (PeerRef, error) {
	if tx == nil || !id.valid() {
		return PeerRef{}, ErrInvalid
	}
	rows, err := sqlcgen.New(tx).ListAWGPeerTargets(ctx, sqlcgen.ListAWGPeerTargetsParams{
		DeviceID: id.DeviceID, OwnerID: id.OwnerID, ProfileID: id.ProfileID,
	})
	if err != nil {
		return PeerRef{}, fmt.Errorf("list AWG entry receipts: %w", err)
	}
	if len(rows) != 1 {
		return PeerRef{}, ErrDeliveryChanged
	}
	r := rows[0]
	if r.NodeID == uuid.Nil || r.BindingID == uuid.Nil || r.DeviceRevision <= 0 || r.DeliveryRevision <= 0 {
		return PeerRef{}, ErrDeliveryChanged
	}
	return PeerRef{Identity: id, Target: Target{NodeID: r.NodeID, BindingID: r.BindingID},
		DeviceRevision: r.DeviceRevision, DeliveryRevision: r.DeliveryRevision}, nil
}

// ResolveConfirmedPeer reads the peer address authorized by the current receipt
// and access policy in the caller's snapshot. The caller must use a read-only
// Repeatable Read or Serializable transaction and resolve again for a new plan.
func ResolveConfirmedPeer(ctx context.Context, tx pgx.Tx, ref PeerRef) (netip.Addr, error) {
	ip, err := CheckPeerContinuity(ctx, tx, ref)
	if err != nil {
		return netip.Addr{}, err
	}
	return ip, nil
}

// CheckPeerContinuity may return an address with ErrPeerRevision ONLY to
// compare a previously installed route. Never install or extend a permission
// from that observation. The selected device itself must still be authorized,
// previously confirmed, unrevoked and unchanged even while the set shrinks.
func CheckPeerContinuity(ctx context.Context, tx pgx.Tx, ref PeerRef) (netip.Addr, error) {
	return CheckPeerContinuityUntil(ctx, tx, ref, time.Time{})
}

// CheckPeerContinuityUntil also bounds an existing or proposed route by the
// confirmed device lease. A stale deadline cannot keep a prior policy alive.
func CheckPeerContinuityUntil(ctx context.Context, tx pgx.Tx, ref PeerRef, until time.Time) (netip.Addr, error) {
	if tx == nil || !ref.valid() || ref.NodeID == uuid.Nil || ref.BindingID == uuid.Nil ||
		ref.DeviceRevision <= 0 || ref.DeliveryRevision <= 0 {
		return netip.Addr{}, ErrInvalid
	}

	current, err := peerTarget(ctx, tx, ref.Identity)
	if err != nil {
		return netip.Addr{}, err
	}
	if current.Target != ref.Target || current.DeviceRevision != ref.DeviceRevision || current.DeliveryRevision < ref.DeliveryRevision {
		return netip.Addr{}, ErrDeliveryChanged
	}
	return checkPeerReceipt(ctx, tx, ref, until)
}

func checkPeerReceipt(ctx context.Context, tx pgx.Tx, ref PeerRef, until time.Time) (netip.Addr, error) {
	receipt, err := sqlcgen.New(tx).ReadAWGDelivery(ctx, sqlcgen.ReadAWGDeliveryParams{
		BindingID: ref.BindingID, OwnerID: ref.OwnerID,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return netip.Addr{}, ErrDeliveryChanged
	}
	if err != nil {
		return netip.Addr{}, fmt.Errorf("read confirmed AWG peer receipt: %w", err)
	}
	if receipt.BindingID != ref.BindingID || receipt.OwnerID != ref.OwnerID ||
		receipt.ProfileID != ref.ProfileID || receipt.NodeID != ref.NodeID ||
		receipt.Revision < ref.DeliveryRevision || (receipt.Phase != "active" && receipt.Phase != "applying") ||
		receipt.BindingDigest == "" ||
		!slices.Contains(receipt.ConfirmedDevices, ref.DeviceID) {
		return netip.Addr{}, ErrDeliveryChanged
	}

	// load restricts the active roster to acknowledged IDs and recomputes
	// the digest using the binding and the node's current geometry.
	var state deliveryState
	if err := state.load(ctx, tx, ref.Target, ref.Identity, false, receipt.ConfirmedDevices); err != nil {
		return netip.Addr{}, err
	}
	if receipt.Leased != state.leased || receipt.Leased && (receipt.LeaseExpiresAt <= time.Now().Unix() ||
		!until.IsZero() && until.After(time.Unix(receipt.LeaseExpiresAt, 0)) ||
		state.accountEnd != nil && receipt.LeaseExpiresAt > state.accountEnd.Unix()) {
		return netip.Addr{}, ErrDeliveryChanged
	}
	if state.selected.Identity != ref.Identity || state.selected.Revision != ref.DeviceRevision ||
		state.digest != receipt.BindingDigest {
		return netip.Addr{}, ErrDeliveryChanged
	}
	if receipt.Revision > ref.DeliveryRevision || receipt.Phase != "active" ||
		receipt.ReductionRequested || receipt.ApplyingDevice != nil || !slices.Equal(state.deviceIDs(), receipt.ConfirmedDevices) {
		return state.selected.PeerIP, ErrPeerRevision
	}
	return state.selected.PeerIP, nil
}

// Store reserves addresses without delivering credentials or authorizing access.
type Store struct{ pool *pgxpool.Pool }

// NewStore creates the private AWG device store.
func NewStore(pool *pgxpool.Pool) *Store { return &Store{pool: pool} }

// OwnerVersion binds a trusted service's next explicit authorization to the
// current account association. No link history or Telegram ID is returned.
func (s *Store) OwnerVersion(ctx context.Context, owner uuid.UUID, telegramID int64) (int64, error) {
	if s == nil || s.pool == nil || owner == uuid.Nil || telegramID <= 0 {
		return 0, ErrInvalid
	}
	var version int64
	err := pgx.BeginTxFunc(ctx, s.pool, pgx.TxOptions{}, func(tx pgx.Tx) error {
		if err := access.LockAWGDeviceOwner(ctx, tx, owner, telegramID); err != nil {
			return fmt.Errorf("lock account mapping: %w", err)
		}
		var err error
		version, err = sqlcgen.New(tx).AWGOwnerVersion(ctx, owner)
		if err != nil {
			return fmt.Errorf("read account generation: %w", err)
		}
		return nil
	})
	if err != nil {
		return 0, fmt.Errorf("read AWG owner version: %w", err)
	}
	if version <= 0 {
		return 0, ErrInvalid
	}
	return version, nil
}

func (o OwnerIssue) lockOwner(ctx context.Context, tx pgx.Tx) error {
	if err := access.LockAWGDeviceOwner(ctx, tx, o.OwnerID, o.TelegramID); err != nil {
		return fmt.Errorf("lock owner association: %w", err)
	}
	version, err := sqlcgen.New(tx).AWGOwnerVersion(ctx, o.OwnerID)
	if err != nil {
		return fmt.Errorf("check AWG account version: %w", err)
	}
	if version < 1 || version != o.OwnerVersion {
		return ErrInvalid
	}
	return nil
}

// Reserve creates an immutable device reservation or returns an exact active replay.
// The caller must independently authorize and confirm any later node application.
func (s *Store) Reserve(ctx context.Context, wanted Reservation) (Device, error) {
	if (wanted.PSKSHA256 != "" && !wire.ValidAWGPSKDigest(wanted.PSKSHA256)) || !wanted.valid() || !validPublicKey(wanted.PublicKey) || !wanted.PeerIP.Is4() {
		return Device{}, ErrInvalid
	}

	return s.reserve(ctx, wanted, Target{}, nil)
}

// ReserveForOwner allocates only public material. The agent is contacted
// separately after a new operation for this exact device has been authorized.
func (s *Store) ReserveForOwner(ctx context.Context, target Target, o OwnerIssue) (int64, error) {
	if !o.valid() || !o.validAssertion() || target.NodeID == uuid.Nil || target.BindingID == uuid.Nil {
		return 0, ErrInvalid
	}
	ctx, cancel := context.WithDeadline(ctx, time.Unix(o.IssuedAt+60, 0))
	defer cancel()
	wanted := Reservation{Identity: o.Identity, PublicKey: o.PublicKey, PSKSHA256: o.PSKSHA256}
	// The nonblocking access locks can collide with a membership update.
	// Restart only a rolled-back lock attempt. Never retry a denial, a
	// consumed operation, an uncertain commit or an agent request.
	for wait := 10 * time.Millisecond; ; wait = min(2*wait, 80*time.Millisecond) {
		v, err := s.reserve(ctx, wanted, target, &o)
		if !errors.Is(err, access.ErrAWGDeviceAccessBusy) {
			return v.Revision, err
		}
		select {
		case <-ctx.Done():
			return 0, fmt.Errorf("wait for AWG reservation locks: %w", ctx.Err())
		case <-time.After(wait):
		}
	}
}

func (s *Store) reserve(ctx context.Context, wanted Reservation, target Target, proof *OwnerIssue) (Device, error) {
	var result Device
	err := pgx.BeginTxFunc(ctx, s.pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
		legacy := subscribers.New(tx)
		// The existing Go allocator holds the same lock. Read legacy
		// reservations in a separate statement after acquiring it.
		if err := legacy.LockAWGPeerPool(ctx, wanted.ProfileID); err != nil {
			return fmt.Errorf("lock AWG pool: %w", err)
		}
		subnet, err := legacy.LockAWGDeviceProfileSubnet(ctx, subscribers.LockAWGDeviceProfileSubnetParams{
			ProfileID: wanted.ProfileID, DefaultSubnet: catalog.DefaultAWGSubnet,
		})
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrInvalid
		}
		if err != nil {
			return fmt.Errorf("lock AWG profile: %w", err)
		}
		profile, ok := peerPool(subnet)
		if !ok {
			return ErrInvalid
		}
		if proof != nil {
			ip, err := allocateOwnerPeer(ctx, tx, profile, target, *proof)
			if err != nil {
				return err
			}
			wanted.PeerIP = ip
		}
		if !profile.permits(wanted.PeerIP) {
			return ErrInvalid
		}
		subnets, err := legacy.AWGDeviceBindingSubnets(ctx, wanted.ProfileID)
		if err != nil {
			return fmt.Errorf("read AWG binding subnets: %w", err)
		}
		for _, subnet := range subnets {
			effective, ok := peerPool(subnet)
			if !ok || effective != profile || !effective.permits(wanted.PeerIP) {
				return ErrConflict
			}
		}
		if _, err := legacy.LockAWGDeviceOwner(ctx, wanted.OwnerID); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return ErrInvalid
			}
			return fmt.Errorf("lock AWG owner: %w", err)
		}
		conflict, err := legacy.AWGDeviceLegacyConflict(ctx, subscribers.AWGDeviceLegacyConflictParams{
			ProfileID: wanted.ProfileID, PeerIp: wanted.PeerIP.String(), PublicKey: wanted.PublicKey,
		})
		if err != nil {
			return fmt.Errorf("check legacy AWG reservations: %w", err)
		}
		if conflict {
			return ErrConflict
		}

		q := sqlcgen.New(tx)
		existing, err := q.ReadAWGDevice(ctx, wanted.DeviceID)
		if err == nil {
			result = fromRow(existing)
			if result.Revoked || result.Reservation != wanted {
				return ErrConflict
			}
			return nil
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("read AWG device reservation: %w", err)
		}
		active, err := q.ListActiveAWGDevices(ctx, sqlcgen.ListActiveAWGDevicesParams{
			OwnerID: wanted.OwnerID, ProfileID: wanted.ProfileID,
		})
		if err != nil {
			return fmt.Errorf("count active AWG devices: %w", err)
		}
		if len(active) >= wire.AWGDeviceSnapshotMaxDevices {
			return ErrConflict
		}
		row, err := q.InsertAWGDevice(ctx, sqlcgen.InsertAWGDeviceParams{
			DeviceID: wanted.DeviceID, OwnerID: wanted.OwnerID, ProfileID: wanted.ProfileID,
			PublicKey: wanted.PublicKey, PskSha256: wanted.PSKSHA256, PeerIp: wanted.PeerIP,
		})
		if errors.Is(err, pgx.ErrNoRows) {
			// A unique conflict can be an exact retry after a lost response.
			// In Read Committed this statement also sees a concurrent winner.
			row, err = q.ReadAWGDevice(ctx, wanted.DeviceID)
			if errors.Is(err, pgx.ErrNoRows) {
				return ErrConflict
			}
		}
		if err != nil {
			return fmt.Errorf("persist AWG device reservation: %w", err)
		}
		result = fromRow(row)
		if result.Revoked || result.Reservation != wanted {
			return ErrConflict
		}
		return nil
	})
	if err != nil {
		return Device{}, fmt.Errorf("reserve AWG device: %w", err)
	}
	return result, nil
}

// Revoke records withdrawal intent for exactly one device using its current
// revision. Tombstones keep the ID, public key and address reserved.
func (s *Store) Revoke(ctx context.Context, identity Identity, expectedRevision int64) (Device, error) {
	if !identity.valid() || expectedRevision <= 0 {
		return Device{}, ErrInvalid
	}
	return revokeDevice(ctx, sqlcgen.New(s.pool), identity, expectedRevision)
}

func revokeDevice(ctx context.Context, q *sqlcgen.Queries, identity Identity, expectedRevision int64) (Device, error) {
	row, err := q.RevokeAWGDevice(ctx, sqlcgen.RevokeAWGDeviceParams{
		DeviceID: identity.DeviceID, OwnerID: identity.OwnerID, ProfileID: identity.ProfileID, ExpectedRevision: expectedRevision,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return Device{}, ErrConflict
	}
	if err != nil {
		return Device{}, fmt.Errorf("revoke AWG device: %w", err)
	}
	return fromRow(row), nil
}

// Snapshot reads the full-set version and active devices under one database
// snapshot. Each insert or successful CAS revoke advances the version by one.
func (s *Store) Snapshot(ctx context.Context, ownerID, profileID uuid.UUID) (Snapshot, error) {
	if ownerID == uuid.Nil || profileID == uuid.Nil {
		return Snapshot{}, ErrInvalid
	}
	var out Snapshot
	err := pgx.BeginTxFunc(ctx, s.pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		var err error
		out, err = readSnapshot(ctx, tx, ownerID, profileID)
		return err
	})
	if err != nil {
		return Snapshot{}, fmt.Errorf("read AWG device snapshot: %w", err)
	}
	return out, nil
}

func readSnapshot(ctx context.Context, tx pgx.Tx, ownerID, profileID uuid.UUID) (Snapshot, error) {
	q := sqlcgen.New(tx)
	version, err := q.AWGDeviceSetVersion(ctx, sqlcgen.AWGDeviceSetVersionParams{OwnerID: ownerID, ProfileID: profileID})
	if err != nil {
		return Snapshot{}, fmt.Errorf("read AWG device set version: %w", err)
	}
	rows, err := q.ListActiveAWGDevices(ctx, sqlcgen.ListActiveAWGDevicesParams{OwnerID: ownerID, ProfileID: profileID})
	if err != nil {
		return Snapshot{}, fmt.Errorf("read active AWG devices: %w", err)
	}
	out := Snapshot{Version: version, Devices: make([]Device, 0, len(rows))}
	for _, row := range rows {
		out.Devices = append(out.Devices, fromRow(row))
	}
	return out, nil
}

func (i Identity) valid() bool {
	return i.DeviceID != uuid.Nil && i.OwnerID != uuid.Nil && i.ProfileID != uuid.Nil
}

func validPublicKey(key string) bool {
	const zero = "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA="
	if len(key) != len(zero) || key == zero {
		return false
	}
	raw, err := base64.StdEncoding.Strict().DecodeString(key)
	return err == nil && len(raw) == 32 && base64.StdEncoding.EncodeToString(raw) == key
}

func peerPool(subnet string) (addressPool, bool) {
	prefix, err := netip.ParsePrefix(subnet)
	if err != nil || !prefix.Addr().Is4() || prefix.Bits() < 8 || prefix.Bits() > 30 {
		return addressPool{}, false
	}
	network := prefix.Masked()
	// Match the gateway derivation of the served AWG inbound.
	gateway := prefix.Addr().As4()
	gateway[3]++
	server := netip.AddrFrom4(gateway)
	valid := network.Contains(server) && network.Contains(server.Next()) && server != network.Addr()
	return addressPool{network: network, gateway: server}, valid
}

type addressPool struct {
	network netip.Prefix
	gateway netip.Addr
}

func (p addressPool) permits(ip netip.Addr) bool {
	return p.network.Contains(ip) && p.network.Contains(ip.Next()) &&
		ip.Compare(p.network.Addr().Next()) > 0 && ip != p.gateway
}
func fromRow(row sqlcgen.PanelAwgDevice) Device {
	return Device{
		Reservation: Reservation{
			Identity:  Identity{DeviceID: row.DeviceID, OwnerID: row.OwnerID, ProfileID: row.ProfileID},
			PublicKey: row.PublicKey, PSKSHA256: row.PskSha256, PeerIP: row.PeerIp,
		},
		Revision: row.Revision, Revoked: row.Revoked,
	}
}

// The caller reads the previous receipt and claims a new revision in the
// same repeatable-read transaction. A concurrent change to the delivery row
// makes BeginAWGDelivery fail rather than publishing a stale set.
func requestedDevices(ctx context.Context, q *sqlcgen.Queries, target Target, id Identity) ([]uuid.UUID, string, error) {
	ids := []uuid.UUID{id.DeviceID}
	row, err := q.ReadAWGDelivery(ctx, sqlcgen.ReadAWGDeliveryParams{BindingID: target.BindingID, OwnerID: id.OwnerID})
	if errors.Is(err, pgx.ErrNoRows) {
		return ids, "", nil
	}
	if err != nil {
		return nil, "", fmt.Errorf("read prior AWG device receipt: %w", err)
	}
	if row.NodeID != target.NodeID || row.ProfileID != id.ProfileID {
		return nil, "", ErrInvalid
	}
	if row.Phase == "withdrawn" {
		return ids, "", nil
	}
	if row.Phase != "active" || row.Leased && row.LeaseExpiresAt <= time.Now().Unix() || len(row.ConfirmedDevices) == 0 || row.BindingDigest == "" {
		return nil, "", ErrDeliveryChanged
	}
	// A new owner must first see a confirmed withdrawal of the old roster.
	stale, err := q.StaleAWGReceipt(ctx, sqlcgen.StaleAWGReceiptParams{OwnerID: id.OwnerID, Devices: row.ConfirmedDevices})
	if err != nil {
		return nil, "", fmt.Errorf("verify prior AWG owner version: %w", err)
	}
	if stale {
		return nil, "", ErrDeliveryChanged
	}
	return append(ids, row.ConfirmedDevices...), row.BindingDigest, nil
}

func (s *Store) deliveryState(ctx context.Context, target Target, id Identity, prior int64, allowed []uuid.UUID, proof *OwnerIssue, capAt int64) (deliveryState, error) {
	var state deliveryState
	opts := pgx.TxOptions{IsoLevel: pgx.RepeatableRead}
	if prior < 0 {
		opts.AccessMode = pgx.ReadOnly
	}
	err := pgx.BeginTxFunc(ctx, s.pool, opts, func(tx pgx.Tx) error {
		if err := state.load(ctx, tx, target, id, prior == 0, allowed); err != nil {
			return err
		}
		q := sqlcgen.New(tx)
		var err error
		if proof != nil {
			if err := proof.checkIssue(ctx, tx, &state); err != nil {
				return err
			}
			state.proof = proof
			if prior == 0 {
				if err := claimOwnerOperation(ctx, q, proof.OperationID); err != nil {
					return err
				}
			}
		}
		if prior >= 0 {
			if err := q.MarkAWGWriter(ctx); err != nil {
				return fmt.Errorf("declare AWG writer version: %w", err)
			}
		}
		switch {
		case prior == 0:
			state.revision, err = q.BeginAWGDelivery(ctx, sqlcgen.BeginAWGDeliveryParams{Leased: state.leased, ApplyingDevice: id.DeviceID, BindingID: target.BindingID, NodeID: target.NodeID, OwnerID: id.OwnerID, ProfileID: id.ProfileID})
		case prior > 0:
			state.revision, err = q.RefreshAWGDelivery(ctx, sqlcgen.RefreshAWGDeliveryParams{BindingID: target.BindingID, OwnerID: id.OwnerID, Revision: prior})
		}
		if err != nil {
			return fmt.Errorf("reserve AWG delivery revision: %w", err)
		}
		if prior >= 0 {
			return state.stageLease(ctx, q, target, id, 0, 0, capAt)
		}
		return nil
	})
	if err != nil {
		return deliveryState{}, fmt.Errorf("read AWG delivery: %w", err)
	}
	return state, nil
}

// Keep database-specific no-row handling outside the reconciliation policy.
func (s *Store) claimDue(ctx context.Context, live bool) (sqlcgen.PanelAwgDelivery, bool, error) {
	row, err := sqlcgen.New(s.pool).ClaimDueAWGDelivery(ctx, live)
	if errors.Is(err, pgx.ErrNoRows) {
		return sqlcgen.PanelAwgDelivery{}, false, nil
	}
	if err != nil {
		return sqlcgen.PanelAwgDelivery{}, false, fmt.Errorf("claim due AWG delivery: %w", err)
	}
	return row, true, nil
}

func (state *deliveryState) loadBinding(ctx context.Context, tx pgx.Tx, target Target, id Identity) error {
	end, err := access.CheckAWGDeviceAccessDeadline(ctx, tx, id.OwnerID, id.ProfileID, target.BindingID, target.NodeID)
	if err != nil {
		return fmt.Errorf("authorize AWG device: %w", err)
	}
	state.accountEnd = end
	state.leased, err = leaseMode(ctx, sqlcgen.New(tx), target, id.ProfileID)
	if err != nil {
		return fmt.Errorf("read AWG delivery protocol: %w", err)
	}
	bindings, err := catalog.NewPushed(tx).Bindings(ctx, target.NodeID)
	if err != nil {
		return fmt.Errorf("read target AWG binding: %w", err)
	}
	if state.leased {
		if _, err := leaseInputs(bindings); err != nil {
			return err
		}
	}
	for _, b := range bindings {
		if b.ID == target.BindingID && b.ProfileID == id.ProfileID && b.Protocol == "amneziawg" {
			state.binding = b
			break
		}
	}
	if state.binding.ID == uuid.Nil {
		return ErrInvalid
	}
	return state.loadBindingGeometry(ctx, tx, target)
}

func (state *deliveryState) loadBindingGeometry(ctx context.Context, tx pgx.Tx, target Target) error {
	if state.binding.AwgProtocol != nil && *state.binding.AwgProtocol == 3 {
		if state.binding.Engine != nil && *state.binding.Engine != "amneziawg" {
			return ErrInvalid
		}
		if err := fleet.CheckAWG3DeviceCore(ctx, tx, target.NodeID); err != nil {
			var refusal *fleet.CoreGateError
			if errors.As(err, &refusal) {
				return ErrInvalid
			}
			return fmt.Errorf("check AWG device generation: %w", err)
		}
		facts, found, err := fleet.NewNodes(tx).RenderFacts(ctx, target.NodeID)
		if err != nil {
			return fmt.Errorf("read AWG device generation: %w", err)
		}
		if !found {
			return ErrInvalid
		}
		state.geometry, err = awgprofile.ParseGeometry3(facts.Awg3Geometry)
		if err != nil {
			return ErrInvalid
		}
	}
	return nil
}

func (state *deliveryState) load(ctx context.Context, tx pgx.Tx, target Target, id Identity, initial bool, allowed []uuid.UUID) error {
	if err := state.loadBinding(ctx, tx, target, id); err != nil {
		return err
	}
	var err error
	state.Snapshot, err = readSnapshot(ctx, tx, id.OwnerID, id.ProfileID)
	if err != nil {
		return err
	}
	q := sqlcgen.New(tx)
	var previousDigest string
	if initial {
		allowed, previousDigest, err = requestedDevices(ctx, q, target, id)
		if err != nil {
			return err
		}
	}
	// Validate only the roster in scope. An unconfirmed reservation
	// must neither widen nor invalidate a previously accepted set.
	if allowed != nil {
		state.restrict(allowed)
	}
	for _, v := range state.Devices {
		if v.Identity == id {
			state.selected = v
		}
	}
	if len(state.Devices) == 0 || initial && state.selected.DeviceID == uuid.Nil {
		return ErrInvalid
	}
	state.digest, err = bindingDigest(state.binding, state.Devices, state.geometry)
	if err != nil {
		return err
	}
	if previousDigest != "" && previousDigest != state.digest {
		// The sweep must retire the old binding before a fresh issue.
		return ErrDeliveryChanged
	}

	return nil
}

// Retry only a known lock conflict after the receipt transaction rolled back.
// Never replay the agent call, a permission denial or an uncertain commit.
func (s *Store) acceptDelivery(ctx context.Context, target Target, id Identity, sent deliveryState, allowed []uuid.UUID) (deliveryState, error) {
	// Independent owners can briefly contend on the same squad or node.
	// Use the caller's operation deadline, not a shorter admission cutoff.
	for wait := 10 * time.Millisecond; ; wait = min(2*wait, 80*time.Millisecond) {
		after, err := s.tryAcceptDelivery(ctx, target, id, sent, allowed)
		if !errors.Is(err, access.ErrAWGDeviceAccessBusy) {
			return after, err
		}
		select {
		case <-ctx.Done():
			return deliveryState{}, fmt.Errorf("wait for AWG receipt locks: %w", ctx.Err())
		case <-time.After(wait):
		}
	}
}

// The provisional receipt remains invisible until commit. A revocation can
// finish while the UPDATE is waiting on another transaction. Read committed
// sees that change after the wait. Hold the exact device rows through commit
// so that another revoke cannot race the final roster check.
func (s *Store) tryAcceptDelivery(ctx context.Context, target Target, id Identity, sent deliveryState, allowed []uuid.UUID) (deliveryState, error) {
	var after deliveryState
	err := pgx.BeginTxFunc(ctx, s.pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
		q := sqlcgen.New(tx)
		if err := q.MarkAWGWriter(ctx); err != nil {
			return fmt.Errorf("declare AWG receipt writer: %w", err)
		}
		if err := finishDelivery(ctx, q, target.BindingID, id.OwnerID, sent.revision, "applying", allowed, sent.digest, sent.lease); err != nil {
			return err
		}
		locked, err := q.LockAWGReceiptDevices(ctx, sqlcgen.LockAWGReceiptDevicesParams{OwnerID: id.OwnerID, ProfileID: id.ProfileID, DeviceIds: allowed})
		if err != nil {
			return fmt.Errorf("lock AWG receipt devices: %w", err)
		}
		if !slices.Equal(locked, allowed) {
			return ErrDeliveryChanged
		}
		if err := access.LockAWGDeviceAccess(ctx, tx, id.OwnerID, id.ProfileID, target.BindingID, target.NodeID); err != nil {
			return fmt.Errorf("fence AWG receipt access: %w", err)
		}
		if err := after.load(ctx, tx, target, id, false, allowed); err != nil {
			return err
		}
		if sent.proof != nil {
			if err := sent.proof.checkIssue(ctx, tx, &after); err != nil {
				return err
			}
		}
		if sent.leased != after.leased || sent.leased && !sent.lease.validAt(after.accountEnd) {
			return ErrInvalid
		}
		if !sent.matches(after) {
			return ErrDeliveryChanged
		}
		if sent.proof != nil {
			after.parameters.PSKSHA256 = after.selected.PSKSHA256
			after.parameters.BindingID = target.BindingID
			after.parameters.DeliveryRevision = sent.revision
		}
		return nil
	})
	if err != nil {
		return after, fmt.Errorf("commit AWG receipt: %w", err)
	}
	return after, nil
}

func (o OwnerIssue) check(ctx context.Context, tx pgx.Tx, state *deliveryState) error {
	if (state.geometry != nil) != o.Generation3 || state.selected.Identity != o.Identity || state.selected.PublicKey != o.PublicKey || state.selected.PSKSHA256 != o.PSKSHA256 {
		return ErrInvalid
	}
	if err := o.lockOwner(ctx, tx); err != nil {
		return fmt.Errorf("lock AWG account mapping: %w", err)
	}
	if !o.fresh() {
		return ErrInvalid
	}
	var err error
	state.parameters, err = state.clientParameters()
	return err
}

func (o OwnerIssue) checkIssue(ctx context.Context, tx pgx.Tx, state *deliveryState) error {
	if err := o.check(ctx, tx, state); err != nil {
		return err
	}
	if o.ExpectedRevision > 0 && state.selected.Revision != o.ExpectedRevision {
		return ErrConflict
	}
	return nil
}

func claimOwnerOperation(ctx context.Context, q *sqlcgen.Queries, operationID uuid.UUID) error {
	if err := q.PruneAWGOwnerIssues(ctx); err != nil {
		return fmt.Errorf("prune AWG owner issues: %w", err)
	}
	count, err := q.ClaimAWGOwnerIssue(ctx, operationID)
	if err != nil {
		return fmt.Errorf("claim AWG owner issue: %w", err)
	}
	if count != 1 {
		return ErrConflict
	}
	return nil
}

// RevokeForOwner records intent, not node confirmation. In particular, loss of
// entitlement must not prevent removal. Schedule reductions before locking the
// device to respect the delivery -> device -> account receipt lock order.
func (s *Store) RevokeForOwner(ctx context.Context, o OwnerIssue, expectedRevision int64) error {
	if !o.valid() || !o.validAssertion() || expectedRevision < 1 {
		return ErrInvalid
	}
	ctx, cancel := context.WithDeadline(ctx, time.Unix(o.IssuedAt+60, 0))
	defer cancel()
	err := pgx.BeginTxFunc(ctx, s.pool, pgx.TxOptions{}, func(tx pgx.Tx) error {
		q := sqlcgen.New(tx)
		if err := claimOwnerOperation(ctx, q, o.OperationID); err != nil {
			return err
		}
		if err := q.MarkAWGWriter(ctx); err != nil {
			return fmt.Errorf("declare AWG withdrawal writer: %w", err)
		}
		if err := q.ScheduleAWGOwnerReduction(ctx, sqlcgen.ScheduleAWGOwnerReductionParams{OwnerID: o.OwnerID, ProfileID: o.ProfileID, DeviceID: o.DeviceID}); err != nil {
			return fmt.Errorf("schedule AWG removal: %w", err)
		}
		v, err := revokeDevice(ctx, q, o.Identity, expectedRevision)
		if err != nil {
			return err
		}
		if v.PublicKey != o.PublicKey || (o.PSKSHA256 != "" && v.PSKSHA256 != o.PSKSHA256) || !o.fresh() {
			return ErrInvalid
		}
		if err := o.lockOwner(ctx, tx); err != nil {
			return fmt.Errorf("lock AWG removal account: %w", err)
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("queue AWG owner removal: %w", err)
	}
	return nil
}

// Called under the same per-profile allocator lock used for legacy peers.
// Tombstones still occupy both the address and the device ID.
func allocateOwnerPeer(ctx context.Context, tx pgx.Tx, p addressPool, target Target, o OwnerIssue) (netip.Addr, error) {
	var none netip.Addr
	if err := access.LockAWGDeviceAccess(ctx, tx, o.OwnerID, o.ProfileID, target.BindingID, target.NodeID); err != nil {
		return none, fmt.Errorf("lock AWG reservation access: %w", err)
	}
	var state deliveryState
	if err := state.loadBinding(ctx, tx, target, o.Identity); err != nil {
		return none, err
	}
	q := sqlcgen.New(tx)
	if err := claimOwnerOperation(ctx, q, o.OperationID); err != nil {
		return none, err
	}
	existing, err := q.ReadAWGDevice(ctx, o.DeviceID)
	switch {
	case err == nil:
		state.selected = fromRow(existing)
		if state.selected.Revoked {
			return none, ErrConflict
		}
	case errors.Is(err, pgx.ErrNoRows):
		first := p.network.Addr().Next().Next()
		last := p.network.Addr().As4()
		for bit := p.network.Bits(); bit < 31; bit++ {
			last[bit/8] |= 1 << (7 - bit%8)
		}
		ip, err := subscribers.New(tx).FindAWGDeviceFreeIP(ctx, subscribers.FindAWGDeviceFreeIPParams{ProfileID: o.ProfileID, FirstIp: first.String(), LastIp: netip.AddrFrom4(last).String(), Gateway: p.gateway.String()})
		if errors.Is(err, pgx.ErrNoRows) {
			return none, ErrConflict
		}
		if err != nil {
			return none, fmt.Errorf("allocate AWG peer: %w", err)
		}
		addr, err := netip.ParseAddr(ip)
		if err != nil {
			return none, ErrInvalid
		}
		state.selected = Device{Reservation: Reservation{Identity: o.Identity, PublicKey: o.PublicKey, PSKSHA256: o.PSKSHA256, PeerIP: addr}}
	default:
		return none, fmt.Errorf("check AWG owner reservation: %w", err)
	}
	state.digest, err = bindingDigest(state.binding, []Device{state.selected}, state.geometry)
	if err != nil {
		return none, err
	}
	if err := o.check(ctx, tx, &state); err != nil {
		return none, err
	}
	return state.selected.PeerIP, nil
}

// Claim the revision and mark only this transaction as aware of owner versions and PSKs. Never
// hold a transaction across the subsequent mTLS reconciliation.
// ResolveDeviceTarget derives identity and entry from the confirmed roster.
// The operator supplies neither owner nor profile.
func ResolveDeviceTarget(ctx context.Context, tx pgx.Tx, device uuid.UUID) (PeerRef, error) {
	if tx == nil || device == uuid.Nil {
		return PeerRef{}, ErrInvalid
	}
	row, err := sqlcgen.New(tx).ReadAWGDevice(ctx, device)
	if err != nil {
		return PeerRef{}, fmt.Errorf("read AWG device: %w", err)
	}
	if row.Revoked {
		return PeerRef{}, ErrInvalid
	}
	return ResolvePeerTarget(ctx, tx, Identity{DeviceID: device, OwnerID: row.OwnerID, ProfileID: row.ProfileID})
}

func (s *Store) deviceLeaseMode(ctx context.Context, target Target, profile uuid.UUID, generation3, enroll bool, probe DeviceLeaseProbe) error {
	if target.NodeID == uuid.Nil || target.BindingID == uuid.Nil || profile == uuid.Nil || probe == nil {
		return ErrInvalid
	}
	opts := pgx.TxOptions{IsoLevel: pgx.Serializable, AccessMode: pgx.ReadOnly}
	var layout leaseLayout
	err := pgx.BeginTxFunc(ctx, s.pool, opts, func(tx pgx.Tx) error {
		var err error
		layout, err = leaseTargetLayout(ctx, tx, target, profile, generation3)
		if err != nil || enroll {
			return err
		}
		return requireLeaseMode(ctx, sqlcgen.New(tx), target, profile)
	})
	if err != nil {
		return fmt.Errorf("read AWG lease layout: %w", err)
	}
	verify, err := probe(ctx, target.NodeID, profile, target.BindingID, layout.digest)
	if err != nil || verify == nil {
		return ErrConflict
	}
	if enroll {
		opts.AccessMode = pgx.ReadWrite
	}
	err = pgx.BeginTxFunc(ctx, s.pool, opts, func(tx pgx.Tx) error {
		current, err := leaseTargetLayout(ctx, tx, target, profile, generation3)
		if err != nil {
			return err
		}
		if current != layout || verify(ctx, fleet.NewNodes(tx)) != nil {
			return ErrConflict
		}
		q := sqlcgen.New(tx)
		if enroll {
			if err := claimLeaseProtocol(ctx, q, target.NodeID); err != nil {
				return err
			}
			if err := q.EnrollAWGLeaseBinding(ctx, sqlcgen.EnrollAWGLeaseBindingParams{BindingID: target.BindingID, NodeID: target.NodeID, ProfileID: profile}); err != nil {
				return fmt.Errorf("enroll AWG lease binding: %w", err)
			}
		}
		return requireLeaseMode(ctx, q, target, profile)
	})
	if err != nil {
		return fmt.Errorf("verify AWG lease binding: %w", err)
	}
	return nil
}

func requireLeaseMode(ctx context.Context, q *sqlcgen.Queries, target Target, profile uuid.UUID) error {
	mode, err := leaseMode(ctx, q, target, profile)
	if err != nil {
		return err
	}
	if !mode {
		return ErrConflict
	}
	return nil
}

func leaseTargetLayout(ctx context.Context, tx pgx.Tx, target Target, profile uuid.UUID, generation3 bool) (leaseLayout, error) {
	var layout leaseLayout
	bindings, err := catalog.NewPushed(tx).Bindings(ctx, target.NodeID)
	if err != nil {
		return layout, fmt.Errorf("read AWG pushed bindings: %w", err)
	}
	inputs, err := leaseInputs(bindings)
	if err != nil {
		return layout, err
	}
	for i, b := range inputs {
		if b.ID == uuid.Nil {
			continue
		}
		state := deliveryState{binding: b}
		if err := state.loadBindingGeometry(ctx, tx, Target{NodeID: target.NodeID, BindingID: b.ID}); err != nil {
			return layout, err
		}
		digest, err := bindingDigest(b, nil, state.geometry)
		if err != nil {
			return layout, err
		}
		layout.slots[i] = leaseSlot{binding: b.ID, profile: b.ProfileID, digest: digest}
		if b.ID == target.BindingID && b.ProfileID == profile && (i == 1) == generation3 {
			layout.digest = digest
		}
	}
	if layout.digest == "" {
		return layout, ErrInvalid
	}
	return layout, nil
}

func claimLeaseProtocol(ctx context.Context, q *sqlcgen.Queries, node uuid.UUID) error {
	if err := q.ClaimAWGLeaseProtocol(ctx, node); err != nil {
		return fmt.Errorf("claim AWG lease protocol: %w", err)
	}
	ok, err := q.AWGLeaseRequired(ctx, node)
	if err != nil {
		return fmt.Errorf("read AWG lease protocol: %w", err)
	}
	if !ok {
		return ErrConflict
	}
	return nil
}

func leaseMode(ctx context.Context, q *sqlcgen.Queries, target Target, profile uuid.UUID) (bool, error) {
	ready, err := q.AWGLeaseBinding(ctx, sqlcgen.AWGLeaseBindingParams{BindingID: target.BindingID, NodeID: target.NodeID, ProfileID: profile})
	if err != nil {
		return ready, fmt.Errorf("read AWG lease binding: %w", err)
	}
	if ready {
		return true, nil
	}
	required, err := q.AWGLeaseRequired(ctx, target.NodeID)
	if required {
		return false, ErrConflict
	}
	if err != nil {
		return false, fmt.Errorf("read required AWG lease mode: %w", err)
	}
	return false, nil
}

// Store the exact command commitment in the same transaction that reserves
// the revision. No secret or client key is copied into the delivery log.
func (d *deliveryState) stageLease(ctx context.Context, q *sqlcgen.Queries, target Target, id Identity, previous, attempt, capAt int64) error {
	if !d.leased {
		return nil
	}
	end := d.accountEnd
	if capAt > 0 && (end == nil || capAt < end.Unix()) {
		limit := time.Unix(capAt, 0)
		end = &limit
	}
	cmd, err := wire.NewAWGDeviceLease(d.command(target, id), previous, end, time.Now())
	if err != nil {
		return fmt.Errorf("build AWG device lease: %w", err)
	}
	raw, err := json.Marshal(cmd)
	if err != nil {
		return ErrInvalid
	}
	digest := wire.AWGDeviceSnapshotDigest(raw)
	n, err := q.StageAWGLease(ctx, sqlcgen.StageAWGLeaseParams{BindingID: target.BindingID, OwnerID: id.OwnerID,
		Revision: d.revision, Previous: previous, ExpectedAttempt: attempt, Pending: cmd.ExpiresAt, Digest: digest})
	if err != nil {
		return fmt.Errorf("stage AWG device lease: %w", err)
	}
	d.lease = leaseProof{attempt: n, previous: previous, until: cmd.ExpiresAt, digest: digest}
	return nil
}

// A sweep never issues a new grant to recover an expired one. Renewals
// keep the roster revision and compare the previous ACK, including the
// attempt number. A reduction cannot extend its predecessor's deadline.
func (s *Store) claimSweep(ctx context.Context, row sqlcgen.PanelAwgDelivery, state *deliveryState, renew bool) error {
	err := pgx.BeginTxFunc(ctx, s.pool, pgx.TxOptions{}, func(tx pgx.Tx) error {
		q := sqlcgen.New(tx)
		if err := q.MarkAWGWriter(ctx); err != nil {
			return fmt.Errorf("declare AWG sweep writer: %w", err)
		}
		var previous, capAt int64
		if renew {
			if !row.Leased || !state.leased || row.Phase != "active" {
				return ErrInvalid
			}
			state.revision = row.Revision
			previous = row.LeaseExpiresAt
		} else {
			rev, err := q.BeginAWGReduction(ctx, sqlcgen.BeginAWGReductionParams{
				BindingID: row.BindingID, OwnerID: row.OwnerID, Revision: row.Revision, ExpectedAttempt: row.LeaseAttempt,
			})
			if err != nil {
				return fmt.Errorf("reserve AWG reduction revision: %w", err)
			}
			state.revision = rev
			capAt = row.LeaseExpiresAt
		}
		return state.stageLease(ctx, q, Target{NodeID: row.NodeID, BindingID: row.BindingID},
			Identity{OwnerID: row.OwnerID, ProfileID: row.ProfileID}, previous, row.LeaseAttempt, capAt)
	})
	if err != nil {
		return fmt.Errorf("claim AWG lease sweep: %w", err)
	}
	return nil
}

// CheckPortOwner runs under the grant, device and delivery locks. It never
// changes the roster. Consume a fresh approval once, before contacting the
// exit, then repeat all association checks before returning any parameters.
func (o OwnerIssue) CheckPortOwner(ctx context.Context, tx pgx.Tx, ref PeerRef, consume bool) error {
	if tx == nil || !o.valid() || !o.validAssertion() || o.Identity != ref.Identity || o.ExpectedRevision <= 0 || o.ExpectedRevision != ref.DeviceRevision {
		return ErrInvalid
	}
	if err := o.lockOwner(ctx, tx); err != nil {
		return err
	}
	q := sqlcgen.New(tx)
	d, err := q.ReadAWGDevice(ctx, o.DeviceID)
	if err != nil || d.Revoked || d.OwnerID != o.OwnerID || d.OwnerVersion != o.OwnerVersion || d.ProfileID != o.ProfileID || d.Revision != o.ExpectedRevision || d.PublicKey != o.PublicKey || d.PskSha256 != o.PSKSHA256 {
		return ErrConflict
	}
	var state deliveryState
	if err = state.loadBinding(ctx, tx, ref.Target, ref.Identity); err != nil {
		return err
	}
	if (state.geometry != nil) != o.Generation3 || !o.fresh() {
		return ErrConflict
	}
	if consume {
		return claimOwnerOperation(ctx, q, o.OperationID)
	}
	return nil
}
