package contract

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	catalog "github.com/icecompany-tech/iceslab/apps/panel/internal/catalog/contract"
	fleet "github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/contract"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
	metering "github.com/icecompany-tech/iceslab/apps/panel/internal/metering/contract"
	routing "github.com/icecompany-tech/iceslab/apps/panel/internal/routing/contract"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/contract/sqlcgen"
	touchgen "github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/contract/touch/sqlcgen"
	userqueries "github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/users/sqlcgen"
	topology "github.com/icecompany-tech/iceslab/apps/panel/internal/topology/contract"
	wire "github.com/icecompany-tech/iceslab/packages/contract"
)

type store struct{ queries *sqlcgen.Queries }

// AllSquadID is the stable identifier seeded by the system squad migration.
const AllSquadID = "00000000-0000-0000-0000-000000000001"

// EnsureAllSquad repairs the system row without changing any user's membership.
func EnsureAllSquad(ctx context.Context, tx pgx.Tx) error {
	if err := sqlcgen.New(tx).EnsureAllSquad(ctx, uuid.MustParse(AllSquadID)); err != nil {
		return fmt.Errorf("repair the system All squad: %w", err)
	}
	return nil
}

// AttachToAll gives the system squad access to one profile in the caller's
// transaction. A repeated attach preserves the original grant timestamp.
func AttachToAll(ctx context.Context, tx pgx.Tx, profileID uuid.UUID) error {
	if err := EnsureAllSquad(ctx, tx); err != nil {
		return err
	}
	if err := sqlcgen.New(tx).AttachProfileToSquad(ctx, sqlcgen.AttachProfileToSquadParams{
		SquadID: uuid.MustParse(AllSquadID), ProfileID: profileID,
	}); err != nil {
		return fmt.Errorf("attach profile to system All squad: %w", err)
	}
	return nil
}

// LockJournalSubjects resolves the still-live recipients of a deferred batch.
// A concurrent hard delete waits for its dependent history inserts to commit.
func LockJournalSubjects(ctx context.Context, tx pgx.Tx, ids []uuid.UUID) ([]uuid.UUID, error) {
	rows, err := sqlcgen.New(tx).LockJournalSubjects(ctx, ids)
	if err != nil {
		return nil, fmt.Errorf("lock journal subjects: %w", err)
	}
	return rows, nil
}

type JournalTouch struct {
	UserID       uuid.UUID
	Hash, Family string
	At           time.Time
}

// TouchJournalDevices pipelines ordered updates in the caller's transaction.
// Each statement still fences older events against a later touch or re-enrollment.
func TouchJournalDevices(ctx context.Context, tx pgx.Tx, touches []JournalTouch) error {
	if len(touches) == 0 {
		return nil
	}
	params := make([]touchgen.TouchJournalDeviceParams, len(touches))
	for i, t := range touches {
		params[i] = touchgen.TouchJournalDeviceParams{
			UserID: t.UserID, DeviceHash: t.Hash, ClientFamily: t.Family, SeenAt: t.At,
		}
	}
	// pgx Close drains all responses and reports any statement error.
	if err := touchgen.New(tx).TouchJournalDevice(ctx, params).Close(); err != nil {
		return fmt.Errorf("touch observed devices: %w", err)
	}
	return nil
}

// NodeAdmissions compares the authorization portion of the full Fastify push
// at the given time. It neither provisions credentials nor contacts the agent.
// It includes active, unexpired users even when they have no memberships. An
// unreachable node keeps its desired scope. A disabled or deleted node has no
// admissible bindings; this result does not request a push to such a node.
func NodeAdmissions(ctx context.Context, pool *pgxpool.Pool, node uuid.UUID, at time.Time) ([]NodeAdmission, error) {
	var roster []NodeAdmission
	err := pgx.BeginTxFunc(ctx, pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		var err error
		roster, err = NodeAdmissionsInTx(ctx, tx, node, at)
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("desired node admissions: %w", err)
	}
	return roster, nil
}

// NodeAdmissionsInTx computes a node's desired scope from the caller's snapshot.
func NodeAdmissionsInTx(ctx context.Context, tx pgx.Tx, node uuid.UUID, at time.Time) ([]NodeAdmission, error) {
	gates := NewGates(tx, GateSources{Bindings: catalog.NewPushed(tx), Nodes: fleet.NewNodes(tx), Topology: topology.NewReader(tx)})
	return gates.nodeAdmissions(ctx, node, at)
}

// LockAWGDeviceOwner verifies the subscriber pair supplied by the trusted
// caller and keeps it stable through commit. The caller authenticates the
// request and checks entitlement separately. Roll back on any error.
func LockAWGDeviceOwner(ctx context.Context, tx pgx.Tx, ownerID uuid.UUID, telegramID int64) error {
	if tx == nil || ownerID == uuid.Nil || telegramID <= 0 {
		return ErrAWGDeviceAccessDenied
	}
	if _, err := sqlcgen.New(tx).LockAWGDeviceOwnerIdentity(ctx, sqlcgen.LockAWGDeviceOwnerIdentityParams{
		OwnerID: ownerID, TelegramID: telegramID,
	}); err != nil {
		return awgDeviceAccessLockError("owner identity", err)
	}
	return nil
}

// Both source reservations and AWG delivery depend on the same subscriber
// and squad grants. Hold the parents against new FK references and each
// visible child against deletion. In a Serializable transaction the latter
// also detects a ReplaceMembership committed after the initial policy read.
func lockSubscriberGrantRows(ctx context.Context, q *sqlcgen.Queries, userID, profileID uuid.UUID) error {
	if _, err := q.LockAWGDeviceAccessUser(ctx, userID); err != nil {
		return fmt.Errorf("lock subscriber: %w", err)
	}
	groups, err := q.LockAWGDeviceAccessGroups(ctx, userID)
	if err != nil {
		return fmt.Errorf("lock subscriber groups: %w", err)
	}
	if len(groups) == 0 {
		return pgx.ErrNoRows
	}
	if _, err := q.LockAWGDeviceAccessGrants(ctx, sqlcgen.LockAWGDeviceAccessGrantsParams{
		UserID: userID, GroupIds: groups, ProfileID: profileID,
	}); err != nil {
		return fmt.Errorf("lock subscriber grants: %w", err)
	}
	return nil
}

// LockSourceGrantInputs requires the product and membership writer locks.
// Roll back on any error, including a stale snapshot or busy grant.
func LockSourceGrantInputs(ctx context.Context, tx pgx.Tx, userID, profileID uuid.UUID) error {
	if tx == nil || userID == uuid.Nil || profileID == uuid.Nil {
		return ErrPersonalSourceDenied
	}
	err := lockSubscriberGrantRows(ctx, sqlcgen.New(tx), userID, profileID)
	var dbErr *pgconn.PgError
	if errors.Is(err, pgx.ErrNoRows) || (errors.As(err, &dbErr) && dbErr.Code == "55P03") {
		return ErrPersonalSourceDenied
	}
	return err
}

// LockAWGDeviceAccess fences the state used by CheckAWGDeviceAccess through
// receipt commit. Call it in a short Read Committed transaction, after the
// agent call and before a fresh CheckAWGDeviceAccess in the same transaction.
// Roll back the transaction on any error. ErrAWGDeviceAccessBusy permits a
// bounded retry in a new transaction; a denied grant must not be retried.
func LockAWGDeviceAccess(ctx context.Context, tx pgx.Tx, userID, profileID, bindingID, nodeID uuid.UUID) error {
	if tx == nil || userID == uuid.Nil || profileID == uuid.Nil || bindingID == uuid.Nil || nodeID == uuid.Nil {
		return ErrAWGDeviceAccessDenied
	}
	// Writers can take the product fence before the membership lock. Use
	// nonblocking acquisition because the caller may already own a receipt row.
	q := sqlcgen.New(tx)
	locked, err := q.TryLockAWGDeviceAccessProducts(ctx)
	if err != nil {
		return awgDeviceAccessLockError("product policy", err)
	}
	if !locked {
		return ErrAWGDeviceAccessBusy
	}
	locked, err = TryMembershipWrite(ctx, tx, userID)
	if err != nil {
		return err
	}
	if !locked {
		return ErrAWGDeviceAccessBusy
	}

	if err := lockSubscriberGrantRows(ctx, q, userID, profileID); err != nil {
		return awgDeviceAccessLockError("subscriber grants", err)
	}
	if _, err := q.LockAWGDeviceAccessNode(ctx, nodeID); err != nil {
		return awgDeviceAccessLockError("node", err)
	}
	if _, err := q.LockAWGDeviceAccessBinding(ctx, sqlcgen.LockAWGDeviceAccessBindingParams{
		BindingID: bindingID, ProfileID: profileID, NodeID: nodeID,
	}); err != nil {
		return awgDeviceAccessLockError("target binding", err)
	}
	if _, err := q.LockAWGDeviceAccessTopology(ctx, sqlcgen.LockAWGDeviceAccessTopologyParams{
		NodeID: nodeID, ProfileID: profileID, BindingID: bindingID,
	}); err != nil {
		return awgDeviceAccessLockError("bindings, hosts and entries", err)
	}
	if _, err := q.LockAWGDeviceAccessProfiles(ctx, nodeID); err != nil {
		return awgDeviceAccessLockError("profiles", err)
	}
	return nil
}

func awgDeviceAccessLockError(subject string, err error) error {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "55P03" {
		return ErrAWGDeviceAccessBusy
	}
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrAWGDeviceAccessDenied
	}
	return fmt.Errorf("lock AWG device access %s: %w", subject, err)
}

// CheckAWGDeviceAccess authorizes the exact standalone AWG binding for one
// subscriber. Before delivery, use a fresh read-only Repeatable Read transaction.
// After ACK, call it after LockAWGDeviceAccess in the receipt transaction. On refusal,
// the caller must withdraw and withhold publication. Device identity, reservation
// revision and agent acknowledgement are checked by the caller separately.
func CheckAWGDeviceAccess(ctx context.Context, tx pgx.Tx, userID, profileID, bindingID, nodeID uuid.UUID) error {
	_, err := CheckAWGDeviceAccessDeadline(ctx, tx, userID, profileID, bindingID, nodeID)
	return err
}

// CheckAWGDeviceAccessDeadline performs the same full authorization as
// CheckAWGDeviceAccess and returns the authorized account's expiration.
// A nil deadline with a nil error means the account has no expiration.
func CheckAWGDeviceAccessDeadline(ctx context.Context, tx pgx.Tx, userID, profileID, bindingID, nodeID uuid.UUID) (*time.Time, error) {
	return checkAWGAccess(ctx, tx, userID, profileID, bindingID, nodeID, true)
}

// CheckAWGEntryEntitlement evaluates account and squad rights only. An
// unavailable node cannot authorize traffic but must not permanently erase
// an operator decision during an unrelated membership change. Never use
// this narrower check for issue, route admission, or an acknowledgement.
func CheckAWGEntryEntitlement(ctx context.Context, tx pgx.Tx, userID, profileID, bindingID, nodeID uuid.UUID) error {
	_, err := checkAWGAccess(ctx, tx, userID, profileID, bindingID, nodeID, false)
	return err
}

func checkAWGAccess(ctx context.Context, tx pgx.Tx, userID, profileID, bindingID, nodeID uuid.UUID, requireReady bool) (*time.Time, error) {
	if tx == nil || userID == uuid.Nil || profileID == uuid.Nil || bindingID == uuid.Nil || nodeID == uuid.Nil {
		return nil, ErrAWGDeviceAccessDenied
	}

	users := userqueries.New(tx)
	accounts, err := users.LiveUsers(ctx, &userID)
	if err != nil {
		return nil, fmt.Errorf("read AWG device subscriber: %w", err)
	}
	now := kernel.SystemClock{}.Now()
	if len(accounts) != 1 || accounts[0].ID != userID || !awgDeviceSubscriberEligible(accounts[0], now) {
		return nil, ErrAWGDeviceAccessDenied
	}
	memberships, err := users.Memberships(ctx, &userID)
	if err != nil {
		return nil, fmt.Errorf("read AWG device squad memberships: %w", err)
	}
	groups := make([]uuid.UUID, 0, len(memberships))
	for _, member := range memberships {
		if member.UserID != userID || member.GroupID == uuid.Nil {
			return nil, ErrAWGDeviceAccessDenied
		}
		groups = append(groups, member.GroupID)
	}
	if len(groups) == 0 {
		return nil, ErrAWGDeviceAccessDenied
	}

	if requireReady {
		nodes := fleet.NewNodes(tx)
		node, found, err := nodes.Live(ctx, nodeID)
		if err != nil {
			return nil, fmt.Errorf("read AWG device node: %w", err)
		}
		if !found || (node.Status != "online" && node.Status != "degraded") {
			return nil, ErrAWGDeviceAccessDenied
		}
		configured, err := nodes.MembershipNodes(ctx, &nodeID)
		if err != nil {
			return nil, fmt.Errorf("read AWG device inbound state: %w", err)
		}
		if len(configured) != 1 || configured[0].ID != nodeID || !configured[0].Configured {
			return nil, ErrAWGDeviceAccessDenied
		}

	}
	graph := topology.NewReader(tx)
	entries, err := graph.MembershipCascadeEntries(ctx, []uuid.UUID{nodeID})
	if err != nil {
		return nil, fmt.Errorf("check AWG device cascade entry: %w", err)
	}
	// Existing cascade delivery also needs a receipt for the entry policy.
	// This check has no such receipt and cannot authorize cascade delivery.
	if len(entries) != 0 {
		return nil, ErrAWGDeviceAccessDenied
	}

	pushed := catalog.NewPushed(tx)
	bindings, err := pushed.ServedOn(ctx, []uuid.UUID{nodeID})
	if err != nil {
		return nil, fmt.Errorf("read AWG device bindings: %w", err)
	}
	binding, ok := awgDeviceServingBinding(bindings, profileID, bindingID, nodeID)
	if !ok || len(binding.HostIDs) == 0 {
		return nil, ErrAWGDeviceAccessDenied
	}
	if requireReady {
		// The catalog's socket lookup can exclude one binding. The UDP row must
		// disappear when this binding is excluded, even if TCP uses the same port.
		sockets, err := catalog.NodePortBindings(ctx, tx, nodeID, binding.Port, nil)
		if err != nil {
			return nil, fmt.Errorf("read AWG device binding transport: %w", err)
		}
		if !hasAWGDeviceUDP(sockets) {
			return nil, ErrAWGDeviceAccessDenied
		}
		otherSockets, err := catalog.NodePortBindings(ctx, tx, nodeID, binding.Port, &bindingID)
		if err != nil {
			return nil, fmt.Errorf("verify exact AWG device binding transport: %w", err)
		}
		if hasAWGDeviceUDP(otherSockets) {
			return nil, ErrAWGDeviceAccessDenied
		}
	}
	gates := NewGates(tx, GateSources{Topology: graph})
	reach, err := gates.reachedBindings(ctx, groups, []catalog.ServedBinding{binding})
	if err != nil {
		return nil, err
	}
	if len(reach.bySquad) == 0 || len(reach.forUser(userID, groups, now)) == 0 {
		return nil, ErrAWGDeviceAccessDenied
	}

	if !requireReady {
		return accounts[0].ExpireAt, nil
	}
	subnets, err := gates.store.queries.AWGDeviceBindingSubnets(ctx, profileID)
	if err != nil {
		return nil, fmt.Errorf("read AWG device profile subnets: %w", err)
	}
	if !awgDeviceNetworksAgree(binding, subnets) || !awgDeviceSubscriberEligible(accounts[0], kernel.SystemClock{}.Now()) {
		return nil, ErrAWGDeviceAccessDenied
	}
	return accounts[0].ExpireAt, nil
}

// NeedsAccountWithdrawal is a scheduling hint, never a grant. Use the same
// account eligibility as desiredMembership, independently of subscription URL.
func NeedsAccountWithdrawal(ctx context.Context, tx pgx.Tx, userID uuid.UUID, at time.Time) (bool, error) {
	_, found, err := (&store{queries: sqlcgen.New(tx)}).membershipUser(ctx, userID, at)
	return !found && err == nil, err
}

// DesiredMembership reconciles the current subscriber regardless of which event
// queued the work. The caller owns the transaction and per-user serialization.
func DesiredMembership(ctx context.Context, tx pgx.Tx, userID uuid.UUID, at time.Time) ([]MembershipTarget, error) {
	return desiredMembership(ctx, tx, userID, nil, at)
}

// DesiredNodeMembership computes a child job on its target node only. A nil
// result means the node has since been disabled, deleted or removed.
func DesiredNodeMembership(ctx context.Context, tx pgx.Tx, userID, nodeID uuid.UUID, at time.Time) (*MembershipTarget, error) {
	rows, err := desiredMembership(ctx, tx, userID, &nodeID, at)
	if err != nil || len(rows) == 0 {
		return nil, err
	}
	return &rows[0], nil
}

func (s *store) membershipUser(ctx context.Context, id uuid.UUID, at time.Time) (sqlcgen.MembershipUserRow, bool, error) {
	row, err := s.queries.MembershipUser(ctx, sqlcgen.MembershipUserParams{UserID: id, AsOf: at.Truncate(time.Millisecond)})
	if errors.Is(err, pgx.ErrNoRows) {
		return row, false, nil
	}
	if err != nil {
		return row, false, fmt.Errorf("membership subscriber: %w", err)
	}
	return row, true, nil
}

// NewReach reads the Subscribers' tables.
func NewReach(pool sqlcgen.DBTX) *Reach { return &Reach{store: &store{queries: sqlcgen.New(pool)}} }

func (s *store) ofHosts(ctx context.Context, hosts []HostRef) (map[uuid.UUID]HostReach, error) {
	profiles := make([]uuid.UUID, 0, len(hosts))
	for _, h := range hosts {
		profiles = append(profiles, h.ProfileID)
	}
	grants, err := s.queries.SquadsOfProfiles(ctx, profiles)
	if err != nil {
		return nil, fmt.Errorf("squads of profiles: %w", err)
	}
	squadsOf := map[uuid.UUID][]uuid.UUID{}
	var groups []uuid.UUID
	for _, g := range grants {
		squadsOf[g.ProfileID] = append(squadsOf[g.ProfileID], g.GroupID)
		groups = append(groups, g.GroupID)
	}
	hostRows, err := s.queries.HostRowsOfSquads(ctx, groups)
	if err != nil {
		return nil, fmt.Errorf("host rows of squads: %w", err)
	}
	narrowed := map[uuid.UUID][]uuid.UUID{}
	for _, r := range hostRows {
		narrowed[r.GroupID] = append(narrowed[r.GroupID], r.HostID)
	}
	members, err := s.queries.MembersOfSquads(ctx, groups)
	if err != nil {
		return nil, fmt.Errorf("members of squads: %w", err)
	}
	type member struct {
		id     uuid.UUID
		active bool
	}
	membersOf := map[uuid.UUID][]member{}
	for _, m := range members {
		membersOf[m.GroupID] = append(membersOf[m.GroupID], member{id: m.UserID, active: m.Status == "active"})
	}
	out := make(map[uuid.UUID]HostReach, len(hosts))
	for _, h := range hosts {
		var reach HostReach
		users := map[uuid.UUID]bool{}
		for _, g := range squadsOf[h.ProfileID] {
			if rows, ok := narrowed[g]; ok && !slices.Contains(rows, h.HostID) {
				continue
			}
			reach.Squads++
			for _, m := range membersOf[g] {
				if _, seen := users[m.id]; !seen {
					users[m.id] = m.active
				}
			}
		}
		reach.Users = len(users)
		for id, active := range users {
			if active {
				reach.ActiveUsers = append(reach.ActiveUsers, id)
			}
		}
		out[h.HostID] = reach
	}
	return out, nil
}

func (s *store) usersOfProfiles(ctx context.Context, profiles []uuid.UUID) (map[uuid.UUID]int, error) {
	grants, err := s.queries.SquadsOfProfiles(ctx, profiles)
	if err != nil {
		return nil, fmt.Errorf("squads of profiles: %w", err)
	}
	groups := make([]uuid.UUID, 0, len(grants))
	for _, g := range grants {
		groups = append(groups, g.GroupID)
	}
	members, err := s.queries.MembersOfSquads(ctx, groups)
	if err != nil {
		return nil, fmt.Errorf("members of squads: %w", err)
	}
	membersOf := map[uuid.UUID][]uuid.UUID{}
	for _, m := range members {
		membersOf[m.GroupID] = append(membersOf[m.GroupID], m.UserID)
	}
	people := map[uuid.UUID]map[uuid.UUID]bool{}
	for _, g := range grants {
		if people[g.ProfileID] == nil {
			people[g.ProfileID] = map[uuid.UUID]bool{}
		}
		for _, u := range membersOf[g.GroupID] {
			people[g.ProfileID][u] = true
		}
	}
	out := make(map[uuid.UUID]int, len(people))
	for p, set := range people {
		out[p] = len(set)
	}
	return out, nil
}

func (s *store) grantsOf(ctx context.Context, profile uuid.UUID) ([]Grant, error) {
	grants, err := s.queries.SquadsOfProfiles(ctx, []uuid.UUID{profile})
	if err != nil {
		return nil, fmt.Errorf("squads of profile: %w", err)
	}
	groups := make([]uuid.UUID, 0, len(grants))
	for _, g := range grants {
		groups = append(groups, g.GroupID)
	}
	hostRows, err := s.queries.HostRowsOfSquads(ctx, groups)
	if err != nil {
		return nil, fmt.Errorf("host rows of squads: %w", err)
	}
	members, err := s.queries.MembersOfSquads(ctx, groups)
	if err != nil {
		return nil, fmt.Errorf("members of squads: %w", err)
	}
	at := make(map[uuid.UUID]int, len(groups))
	out := make([]Grant, len(groups))
	for i, g := range groups {
		at[g] = i
	}
	for _, r := range hostRows {
		g := &out[at[r.GroupID]]
		g.Narrowed = true
		g.Hosts = append(g.Hosts, r.HostID)
	}
	for _, m := range members {
		g := &out[at[m.GroupID]]
		g.Members = append(g.Members, m.UserID)
	}
	return out, nil
}

// NewPresets reads the preset columns.
func NewPresets(pool *pgxpool.Pool) *Presets {
	return &Presets{store: &store{queries: sqlcgen.New(pool)}}
}

func (s *store) presetsOf(ctx context.Context, user uuid.UUID) (UserPresets, bool, error) {
	row, err := s.queries.UserPresetColumns(ctx, user)
	if errors.Is(err, pgx.ErrNoRows) {
		return UserPresets{}, false, nil
	}
	if err != nil {
		return UserPresets{}, false, fmt.Errorf("user presets: %w", err)
	}
	squads, err := s.queries.SquadPresetColumnsOfUser(ctx, user)
	if err != nil {
		return UserPresets{}, false, fmt.Errorf("squad presets: %w", err)
	}
	out := UserPresets{User: PresetColumns{RoutingPreset: row.RoutingPreset, CustomID: row.CustomRoutingPresetID}}
	for _, g := range squads {
		out.Squads = append(out.Squads, PresetColumns{RoutingPreset: g.RoutingPreset, CustomID: g.CustomRoutingPresetID})
	}
	return out, true, nil
}

// ActiveSubscriptions counts live subscription links as shown on the operator settings screen.
func (p *People) ActiveSubscriptions(ctx context.Context) (int64, error) {
	count, err := p.store.queries.CountActiveSubscriptions(ctx)
	if err != nil {
		return 0, fmt.Errorf("count active subscription links: %w", err)
	}
	return count, nil
}

// NewPeople reads the users xray names resolve to.
func NewPeople(pool *pgxpool.Pool) *People { return &People{store: &store{queries: sqlcgen.New(pool)}} }

func (s *store) byXrayNames(ctx context.Context, ids []uuid.UUID, userNames []string) (map[string]Person, error) {
	out := map[string]Person{}
	if len(ids) > 0 {
		rows, err := s.queries.UsersByIDs(ctx, ids)
		if err != nil {
			return nil, fmt.Errorf("users by id: %w", err)
		}
		for _, r := range rows {
			out[r.ID.String()] = Person{ID: r.ID, Username: r.Username, Status: r.Status}
		}
	}
	if len(userNames) > 0 {
		rows, err := s.queries.UsersByNames(ctx, userNames)
		if err != nil {
			return nil, fmt.Errorf("users by name: %w", err)
		}
		for _, r := range rows {
			if _, seen := out[r.Username]; !seen {
				out[r.Username] = Person{ID: r.ID, Username: r.Username, Status: r.Status}
			}
		}
	}
	return out, nil
}

// NewGates reads the squads and asks the sources for the rest.
func NewGates(db sqlcgen.DBTX, src GateSources) *Gates {
	return &Gates{db: db, store: &store{queries: sqlcgen.New(db)}, src: src}
}

// LockMembership serializes membership writes with node reconciliation for one
// user. Call it before reading membership in a read-committed transaction.
func LockMembership(ctx context.Context, tx pgx.Tx, userID uuid.UUID) error {
	if err := sqlcgen.New(tx).LockMembership(ctx, MembershipLockName(userID)); err != nil {
		return fmt.Errorf("lock membership: %w", err)
	}
	return nil
}

// AllocateAWGPeers reuses or allocates each already-authorized profile's peer.
// The caller supplies a Read Committed transaction and rolls it back on error.
// Results without a usable IP are per profile and do not disable other grants.
func AllocateAWGPeers(ctx context.Context, tx pgx.Tx, userID uuid.UUID, requests []AWGPeerRequest) (map[uuid.UUID]AWGPeerAllocation, error) {
	pools := requestedAWGPools(requests)
	ids := slices.SortedFunc(maps.Keys(pools), func(a, b uuid.UUID) int { return bytes.Compare(a[:], b[:]) })
	allocations := make(map[uuid.UUID]AWGPeerAllocation, len(ids))
	q := sqlcgen.New(tx)
	profiles := catalog.NewPushed(tx)
	for _, profileID := range ids {
		expected := pools[profileID]
		if !expected.first.IsValid() {
			allocations[profileID] = AWGPeerAllocation{State: AWGPeerUnavailable}
			continue
		}

		if err := q.LockAWGPeerPool(ctx, profileID); err != nil {
			return nil, fmt.Errorf("lock AWG peer pool: %w", err)
		}
		subnet, found, err := profiles.LockAWGProfileSubnet(ctx, profileID, catalog.DefaultAWGSubnet)
		if err != nil {
			return nil, fmt.Errorf("read current AWG address pool: %w", err)
		}
		pool, valid := awgSubnet(subnet)
		if !found || !valid || expected != pool {
			allocations[profileID] = AWGPeerAllocation{State: AWGPeerUnavailable}
			continue
		}
		allocation, err := allocateAWGPeer(ctx, q, userID, profileID, pool)
		if err != nil {
			return nil, err
		}
		allocations[profileID] = allocation
	}
	return allocations, nil
}

func allocateAWGPeer(ctx context.Context, q *sqlcgen.Queries, userID, profileID uuid.UUID, pool awgPeerRange) (AWGPeerAllocation, error) {
	first, last := pool.first.String(), pool.last.String()
	// The Go lock orders Go allocators. Fastify shares the unique indexes, so
	// refresh the snapshot after a conflicting insert without aborting the tx.
	for range 12 {
		ip, err := q.AWGPeerIP(ctx, sqlcgen.AWGPeerIPParams{ProfileID: profileID, UserID: userID})
		switch {
		case err == nil:
			return pool.existing(ip), nil
		case !errors.Is(err, pgx.ErrNoRows):
			return AWGPeerAllocation{}, fmt.Errorf("read AWG peer: %w", err)
		}
		result, err := q.TryAllocateAWGPeer(ctx, sqlcgen.TryAllocateAWGPeerParams{
			ProfileID: profileID, UserID: userID, FirstIp: first, LastIp: last,
		})
		switch {
		case errors.Is(err, pgx.ErrNoRows):
			// An external allocator can have filled the last address for
			// this same user between the read above and the scan.
			ip, err := q.AWGPeerIP(ctx, sqlcgen.AWGPeerIPParams{ProfileID: profileID, UserID: userID})
			if err == nil {
				return pool.existing(ip), nil
			}
			if !errors.Is(err, pgx.ErrNoRows) {
				return AWGPeerAllocation{}, fmt.Errorf("read AWG peer after pool exhaustion: %w", err)
			}
			return AWGPeerAllocation{State: AWGPeerExhausted}, nil
		case err != nil:
			return AWGPeerAllocation{}, fmt.Errorf("allocate AWG peer: %w", err)
		case result.Inserted:
			return AWGPeerAllocation{State: AWGPeerReady, IP: result.Ip}, nil
		}
	}
	return AWGPeerAllocation{}, ErrAWGPeerContention
}

// CanCommitAWGPeer rechecks a provisional reservation's grant in one final
// statement of the allocator's Read Committed transaction. A false result or
// an error requires the caller to roll back the reservation. The statement
// does not wait on a new profile lock after taking its authorization snapshot.
func CanCommitAWGPeer(ctx context.Context, tx pgx.Tx, userID, nodeID, profileID uuid.UUID) (bool, error) {
	row, err := sqlcgen.New(tx).AWGPeerCommitSnapshot(ctx, sqlcgen.AWGPeerCommitSnapshotParams{
		UserID: userID, NodeID: nodeID, ProfileID: profileID, DefaultSubnet: catalog.DefaultAWGSubnet,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("recheck AWG peer reservation: %w", err)
	}
	pool := servedAWGPool(catalog.ServedBinding{
		AWGProfileSubnet: row.ProfileSubnet, AWGEffectiveSubnet: row.EffectiveSubnet,
	})
	return allocatableWGKey(row.PublicKey) && pool.subnet != "" &&
		pool.existing(row.Ip).State == AWGPeerReady && row.Ip != pool.gateway.String(), nil
}

// InboundRosterEntry is an active user's explicit scope for a full node push.
// Empty scope removes that user. A missing peer is never sent as a grant.
type InboundRosterEntry struct {
	Request    wire.AddUserRequest
	PendingAWG bool
	Peers      []AWGPeerRequest
}

func InboundRoster(ctx context.Context, tx pgx.Tx, node uuid.UUID, at time.Time) ([]InboundRosterEntry, error) {
	admissions, err := NodeAdmissionsInTx(ctx, tx, node, at)
	if err != nil {
		return nil, err
	}
	queries := sqlcgen.New(tx)
	users, err := queries.InboundRosterUsers(ctx, at.Truncate(time.Millisecond))
	if err != nil {
		return nil, fmt.Errorf("read full roster users: %w", err)
	}
	bindings, err := catalog.NewPushed(tx).ServedOn(ctx, []uuid.UUID{node})
	if err != nil {
		return nil, fmt.Errorf("read full roster bindings: %w", err)
	}
	if len(admissions) != len(users) {
		return nil, errors.New("inconsistent full roster snapshot")
	}
	awg := servedAWG(bindings)[node]
	profiles := make([]uuid.UUID, 0)
	for _, generation := range awg {
		for _, binding := range generation {
			profiles = append(profiles, binding.ProfileID)
		}
	}
	peers := make(map[uuid.UUID]map[uuid.UUID]string)
	if len(profiles) > 0 {
		userIDs := make([]uuid.UUID, len(users))
		for i, u := range users {
			userIDs[i] = u.ID
		}
		ips, err := queries.InboundRosterPeerIPs(ctx, sqlcgen.InboundRosterPeerIPsParams{ProfileIds: profiles, UserIds: userIDs})
		if err != nil {
			return nil, fmt.Errorf("read full roster peer addresses: %w", err)
		}
		for _, ip := range ips {
			if peers[ip.UserID] == nil {
				peers[ip.UserID] = make(map[uuid.UUID]string)
			}
			peers[ip.UserID][ip.ProfileID] = ip.Ip
		}
	}
	roster := make([]InboundRosterEntry, len(users))
	for i, u := range users {
		admission := admissions[i]
		if admission.UserID != u.ID {
			return nil, errors.New("inconsistent full roster order")
		}
		scope := make(map[uuid.UUID]bool, len(admission.InboundIDs))
		for _, id := range admission.InboundIDs {
			scope[id] = true
		}
		base := membershipRequest(sqlcgen.MembershipUserRow{
			ID: u.ID, ShortID: u.ShortID, Username: u.Username, XrayUuid: u.XrayUuid,
			HysteriaPassword: u.HysteriaPassword, NaivePassword: u.NaivePassword, AmneziawgPublicKey: u.AmneziawgPublicKey,
		})
		request, prep := preparedMembership(base, scope, awg, peers[u.ID])
		if request == nil {
			request = &wire.AddUserRequest{UserID: u.ID.String(), ShortID: u.ShortID, Username: u.Username, InboundIDs: &[]string{}}
		}
		roster[i] = InboundRosterEntry{Request: *request, PendingAWG: !prep.complete, Peers: prep.missing}
	}
	return roster, nil
}

// PresetReferences reads assignments and clears soft-deleted users in a routing edit's transaction.
type PresetReferences struct{}

func (PresetReferences) PresetUse(ctx context.Context, tx pgx.Tx, id uuid.UUID) (routing.PresetUse, error) {
	q := sqlcgen.New(tx)
	users, err := q.PresetUserHolders(ctx, id)
	if err != nil {
		return routing.PresetUse{}, fmt.Errorf("preset users: %w", err)
	}
	squads, err := q.PresetSquadHolders(ctx, id)
	if err != nil {
		return routing.PresetUse{}, fmt.Errorf("preset squads: %w", err)
	}
	out := routing.PresetUse{Users: make([]routing.PresetUser, len(users)), Squads: make([]routing.PresetSquad, len(squads))}
	for i, r := range users {
		out.Users[i] = routing.PresetUser{ID: r.ID, Username: r.Username}
		out.UserCount = int(r.Total)
	}
	for i, r := range squads {
		out.Squads[i] = routing.PresetSquad{ID: r.ID, Name: r.Name}
		out.SquadCount = int(r.Total)
	}
	return out, nil
}
func (PresetReferences) ClearDeletedPresetUsers(ctx context.Context, tx pgx.Tx, id uuid.UUID) error {
	if err := sqlcgen.New(tx).ClearDeletedPresetUsers(ctx, id); err != nil {
		return fmt.Errorf("clear deleted users' preset: %w", err)
	}
	return nil
}

// PruneHWIDDevices applies the scheduled retention window to hwid_user_devices.
func PruneHWIDDevices(ctx context.Context, db sqlcgen.DBTX, now time.Time) (int64, error) {
	cutoff := now.UTC().Truncate(time.Millisecond).Add(-90 * 24 * time.Hour)
	n, err := sqlcgen.New(db).PruneHWIDDevices(ctx, cutoff)
	if err != nil {
		return 0, fmt.Errorf("prune hwid_user_devices: %w", err)
	}
	return n, nil
}

// PruneDeletedUsers erases users in separately committed batches. Tombstones,
// snapshots outside the foreign-key graph and the user row change together.
func PruneDeletedUsers(ctx context.Context, pool *pgxpool.Pool, now time.Time) (int64, error) {
	cutoff := now.UTC().Truncate(time.Millisecond).Add(-30 * 24 * time.Hour)
	var total int64
	for {
		var n int64
		err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
			q := sqlcgen.New(tx)
			ids, e := q.SelectErasedUserBatch(ctx, cutoff)
			if e != nil {
				return fmt.Errorf("select expired user rows: %w", e)
			}
			if len(ids) == 0 {
				return nil
			}
			if e = q.RememberErasedUserSources(ctx, ids); e != nil {
				return fmt.Errorf("remember erased sources: %w", e)
			}
			if e = metering.ForgetErasedUserSnapshots(ctx, tx, ids); e != nil {
				return fmt.Errorf("erase personal metering rows: %w", e)
			}
			n, e = q.DeleteErasedUserBatch(ctx, sqlcgen.DeleteErasedUserBatchParams{Ids: ids, Cutoff: cutoff})
			if e != nil {
				return fmt.Errorf("erase user batch: %w", e)
			}
			if n != int64(len(ids)) {
				return errors.New("erased user batch changed under row lock")
			}
			return nil
		})
		if err != nil {
			return total, fmt.Errorf("prune deleted users: %w", err)
		}
		total += n
		if n < 500 {
			return total, nil
		}
	}
}

// TryMembershipWrite is for operations that already hold an exit-pool row.
// A delivery may hold the shared membership lock while checking that row.
func TryMembershipWrite(ctx context.Context, tx pgx.Tx, userID uuid.UUID) (bool, error) {
	locked, err := sqlcgen.New(tx).TryMembershipWrite(ctx, MembershipLockName(userID))
	if err != nil {
		return false, fmt.Errorf("try membership write: %w", err)
	}
	return locked, nil
}
