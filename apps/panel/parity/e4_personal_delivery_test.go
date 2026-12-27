package parity_test

import (
	"context"
	"errors"
	"net/http"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/app"
	fleet "github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/contract"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/contract/addressinventory"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/exitrights"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/membership"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/contract/productaccess"
	wire "github.com/icecompany-tech/iceslab/packages/contract"
	"github.com/jackc/pgx/v5"
)

// TestE4PersonalDeliveryPostgres follows the real worker from a confirmed
// private lease to the node agent and back through the public subscription.
// The fake is typed at the agent boundary; it never fabricates a subscription,
// lease, or address and records only the closed command/removal identities.
func TestE4PersonalDeliveryPostgres(t *testing.T) {
	withE4SubscriptionRuntime(t, func(f productAccessOperator) {
		fixture := seedProductAccessFixture(t, f)
		f.exec("UPDATE nodes SET address='127.0.0.1' WHERE id=$1", fixture.node)
		f.exec("UPDATE hosts SET security_layer='none' WHERE binding_id = ANY($1::uuid[])", []uuid.UUID{fixture.bindingA, fixture.bindingB})
		f.exec(`UPDATE profiles p SET config=$1::jsonb
			FROM profile_node_bindings b WHERE p.id=b.profile_id AND b.id = ANY($2::uuid[])`,
			`{"subprotocol":"vless","security":"none","securityLayer":"none","flow":""}`,
			[]uuid.UUID{fixture.bindingA, fixture.bindingB})
		f.login(t)

		productID, assignmentID := uuid.New(), uuid.New()
		f.cleanup(func() {
			ctx := context.Background()
			_, _ = f.pool.Exec(ctx, "DELETE FROM panel.product_access_assignments WHERE product_id=$1", productID)
			_, _ = f.pool.Exec(ctx, "DELETE FROM panel.product_access_bindings WHERE product_id=$1", productID)
			_, _ = f.pool.Exec(ctx, "DELETE FROM panel.product_access_products WHERE product_id=$1", productID)
		})
		status, body := f.request(t, true, http.MethodPut, "/api/product-access/products/"+productID.String(), map[string]any{
			"expectedVersion": 0,
			"bindingIds":      []string{fixture.bindingA.String()},
		}, f.origin)
		if status != http.StatusOK || mapString(body, "status") != "queued" {
			t.Fatalf("seed personal product: HTTP %d (%s)", status, responseError(body))
		}
		status, body = f.request(t, true, http.MethodPut, "/api/product-access/assignments/"+assignmentID.String(), map[string]any{
			"expectedVersion": 0,
			"productId":       productID.String(),
			"userId":          fixture.userA.String(),
			"denied":          false,
			"revoked":         false,
		}, f.origin)
		if status != http.StatusOK || mapString(body, "status") != "queued" {
			t.Fatalf("seed personal assignment: HTTP %d (%s)", status, responseError(body))
		}

		var tokenA, tokenB string
		if err := f.pool.QueryRow(f.ctx, "SELECT subscription_token FROM users WHERE id=$1", fixture.userA).Scan(&tokenA); err != nil {
			t.Fatal("read user A subscription token")
		}
		if err := f.pool.QueryRow(f.ctx, "SELECT subscription_token FROM users WHERE id=$1", fixture.userB).Scan(&tokenB); err != nil {
			t.Fatal("read user B subscription token")
		}

		bridgeDir := strings.TrimSpace(os.Getenv("ICESLAB_E4_BRIDGE_DIR"))
		if bridgeDir != "" {
			registerE4PersonalRelay(t, f, fixture, bridgeDir)
		}
		unsupported := &e4PersonalDeliveryAgent{err: fleet.ErrAgentPersonalSourceUnsupported}
		lease := prepareE4PersonalLease(t, f, fixture, productID)
		status, body = f.request(t, true, http.MethodGet, "/api/product-access", nil, f.origin)
		if status != http.StatusOK || productAccessAssignmentVersion(t, body, assignmentID) != 1 {
			t.Fatal("ordinary personal-source assignment did not start at version 1")
		}
		f.exec("UPDATE nodes SET cores=$1::jsonb WHERE id=$2", `{"personalSourceV1":true}`, fixture.node)
		status, _ = f.request(t, true, http.MethodPut, "/api/product-access/assignments/"+assignmentID.String()+"/personal-source", map[string]any{
			"action": "attach", "expectedVersion": 1, "leaseId": lease.ID, "leaseVersion": lease.Version,
		}, f.origin)
		if status != http.StatusConflict {
			t.Fatal("personal-source attach would displace another ordinary binding on the same node")
		}
		status, body = f.request(t, true, http.MethodGet, "/api/product-access", nil, f.origin)
		if status != http.StatusOK || productAccessAssignmentVersion(t, body, assignmentID) != 1 {
			t.Fatal("overlapping binding refusal changed the ordinary assignment")
		}
		moveE4BindingBToSeparateNode(t, f, fixture)
		f.exec("UPDATE nodes SET cores=$1::jsonb WHERE id=$2", `{"personalSourceV1":false}`, fixture.node)
		status, _ = f.request(t, true, http.MethodPut, "/api/product-access/assignments/"+assignmentID.String()+"/personal-source", map[string]any{
			"action": "attach", "expectedVersion": 1, "leaseId": lease.ID, "leaseVersion": lease.Version,
		}, f.origin)
		if status != http.StatusConflict {
			t.Fatal("personal-source attach bypassed the node capability gate")
		}
		status, body = f.request(t, true, http.MethodGet, "/api/product-access", nil, f.origin)
		if status != http.StatusOK || productAccessAssignmentVersion(t, body, assignmentID) != 1 {
			t.Fatal("capability refusal changed the ordinary assignment")
		}
		f.exec("UPDATE nodes SET cores=$1::jsonb WHERE id=$2", `{"personalSourceV1":true}`, fixture.node)
		status, _ = f.request(t, true, http.MethodPut, "/api/product-access/assignments/"+assignmentID.String()+"/personal-source", map[string]any{
			"action": "attach", "expectedVersion": 1, "leaseId": lease.ID, "leaseVersion": lease.Version + 1,
		}, f.origin)
		if status != http.StatusConflict {
			t.Fatal("wrong lease version did not preserve the ordinary assignment")
		}
		status, body = f.request(t, true, http.MethodGet, "/api/product-access", nil, f.origin)
		if status != http.StatusOK || productAccessAssignmentVersion(t, body, assignmentID) != 1 {
			t.Fatal("wrong lease version changed the ordinary assignment")
		}
		status, body = f.request(t, true, http.MethodPut, "/api/product-access/assignments/"+assignmentID.String()+"/personal-source", map[string]any{
			"action": "attach", "expectedVersion": 1, "leaseId": lease.ID, "leaseVersion": lease.Version,
		}, f.origin)
		if status != http.StatusOK || mapString(body, "status") != "queued" {
			t.Fatalf("attach personal source: HTTP %d (%s)", status, responseError(body))
		}
		status, body = f.request(t, true, http.MethodGet, "/api/product-access", nil, f.origin)
		if status != http.StatusOK || productAccessAssignmentVersion(t, body, assignmentID) != 2 {
			t.Fatal("personal-source attach did not advance assignment version to 2")
		}
		_ = awaitRawSubscription(t, f, tokenA, func(raw string) bool {
			return !rawHasVLESSPort(raw, "443") && rawHasVLESSPort(raw, "444")
		})
		if bridgeDir != "" {
			runE4PersonalMTLSBridge(t, f, fixture, assignmentID, tokenA, bridgeDir)
			return
		}
		if err := app.ReconcilePersonalSources(f.ctx, f.pool, unsupported); err == nil {
			t.Fatal("unsupported personal-source agent was accepted")
		}
		if len(unsupported.removals) != 0 {
			t.Fatal("first unsupported personal-source delivery attempted RemoveUser")
		}

		failed := &e4PersonalDeliveryAgent{err: context.DeadlineExceeded}

		if err := app.ReconcilePersonalSources(f.ctx, f.pool, failed); err == nil {
			t.Fatal("failed personal-source agent was accepted")
		}
		if len(failed.removals) != 1 {
			t.Fatal("timed-out personal-source delivery did not require RemoveUser")
		}
		_ = awaitRawSubscription(t, f, tokenA, func(raw string) bool {
			return !rawHasVLESSPort(raw, "443") && rawHasVLESSPort(raw, "444")
		})
		// Lose both the command ACK and its cleanup ACK. Unlike a roster
		// fence, this uncertain pending request still requires a removal.
		uncertain := &e4PersonalDeliveryAgent{err: context.DeadlineExceeded, removeErr: context.DeadlineExceeded}
		if err := app.ReconcilePersonalSources(f.ctx, f.pool, uncertain); err == nil || len(uncertain.removals) != 1 {
			t.Fatal("lost personal command and removal ACKs were accepted")
		}
		unknown := readE4PersonalReceipt(t, f, fixture)
		if !unknown.Pending || unknown.ExpiresAt <= time.Now().UnixMilli() {
			t.Fatal("expected live uncertain personal request")
		}
		retry := &e4PersonalDeliveryAgent{removeErr: context.DeadlineExceeded}
		owned, err := membership.ReconcilePersonalMembership(f.ctx, f.pool, fixture.userA, fixture.node, retry)
		if !owned || err == nil || len(retry.removals) != 1 || retry.removals[0].revision <= uncertain.removals[0].revision {
			t.Fatal("unknown pending request did not trigger a fenced withdrawal")
		}
		retry.removeErr = nil
		owned, err = membership.ReconcilePersonalMembership(f.ctx, f.pool, fixture.userA, fixture.node, retry)
		if !owned || err != nil || len(retry.removals) != 2 || retry.removals[1].revision <= retry.removals[0].revision {
			t.Fatal("lost withdrawal ACK was mistaken for a live recovery fence")
		}
		agent := &e4PersonalDeliveryAgent{}
		if err := app.ReconcilePersonalSources(f.ctx, f.pool, agent); err != nil {
			t.Fatalf("reconcile personal source: %v", err)
		}
		if len(agent.grants) != 1 {
			t.Fatalf("expected one personal-source grant, got %d", len(agent.grants))
		}
		grant := agent.grants[0]
		assertPersonalDeliveryCommand(t, grant, fixture, "10.77.0.11")
		raw := awaitRawSubscription(t, f, tokenA, func(raw string) bool {
			return rawHasVLESSPort(raw, "443") && rawHasVLESSPort(raw, "444")
		})
		assertPublicRawVLESSBody(t, raw, fixture.userA, fixture.bindingA)
		status, body = f.request(t, true, http.MethodGet, "/api/users/"+fixture.userB.String()+"/endpoints", nil, f.origin)
		if status != http.StatusOK || endpointContainsPort(body, fixture.portA) {
			t.Fatal("personal source leaked to user B")
		}
		squadID := addE4PersonalSquadGrant(t, f, fixture, productID)
		assertE4PersonalPolicy(t, f, fixture, squadID, assignmentID)

		// A repeated successful worker pass may be a no-op, but it must never
		// produce a different fence or identity.
		repeat := &e4PersonalDeliveryAgent{}
		if err := app.ReconcilePersonalSources(f.ctx, f.pool, repeat); err != nil {
			t.Fatalf("repeat personal-source reconcile: %v", err)
		}
		for _, got := range repeat.grants {
			assertPersonalDeliveryCommand(t, got, fixture, "10.77.0.11")
			if got != grant {
				t.Fatal("idempotent personal-source reconcile changed the command fence")
			}
		}

		// Cold recovery shares the real roster lock, authorization checks
		// and fencing path. A valid source becomes pending without removal.
		before := readE4PersonalReceipt(t, f, fixture)
		if before.Pending || before.Revision != grant.Revision || before.ExpiresAt != grant.ExpiresAt ||
			before.AssignmentID != assignmentID || before.BindingID != fixture.bindingA ||
			before.LeaseID.String() != grant.LeaseID || before.LeaseVersion != grant.LeaseVersion {
			t.Fatal("missing confirmed personal receipt before recovery")
		}
		cold := &e4PersonalDeliveryAgent{}
		if err := membership.RecoverPersonalRoster(f.ctx, f.pool, fixture.node, cold); err != nil ||
			len(cold.removals) != 0 || len(cold.grants) != 0 {
			t.Fatal("cold recovery did not preserve the authorized personal slot")
		}
		pending := readE4PersonalReceipt(t, f, fixture)
		fence := pending.Revision
		want := before
		want.Pending, want.Revision = true, fence
		if fence <= before.Revision || pending != want {
			t.Fatal("cold recovery did not fence the exact previous receipt")
		}
		// An already queued NodeChange can run before the source worker.
		// Its ordinary scope is empty, but it must not remove the live source.
		queued := &e4PersonalDeliveryAgent{}
		owned, err = membership.ReconcilePersonalMembership(f.ctx, f.pool, fixture.userA, fixture.node, queued)
		if err != nil || !owned || len(queued.removals) != 0 || len(queued.grants) != 0 ||
			readE4PersonalReceipt(t, f, fixture) != pending {
			t.Fatal("ordinary membership disturbed the pending cold recovery")
		}
		_ = awaitRawSubscription(t, f, tokenA, func(raw string) bool {
			return !rawHasVLESSPort(raw, "443") && rawHasVLESSPort(raw, "444")
		})
		recovery := &e4PersonalDeliveryAgent{}
		if err := app.ReconcilePersonalSources(f.ctx, f.pool, recovery); err != nil || len(recovery.grants) != 1 || recovery.grants[0].Revision <= fence {
			t.Fatalf("no fresh personal delivery after recovery (error=%t, grants=%d, removals=%d)", err != nil, len(recovery.grants), len(recovery.removals))
		}
		assertPersonalDeliveryCommand(t, recovery.grants[0], fixture, "10.77.0.11")
		fresh := readE4PersonalReceipt(t, f, fixture)
		want = before
		want.Revision, want.ExpiresAt = recovery.grants[0].Revision, recovery.grants[0].ExpiresAt
		if fresh != want || len(recovery.removals) != 0 {
			t.Fatal("worker did not confirm a fresh receipt for the original slot")
		}
		_ = awaitRawSubscription(t, f, tokenA, func(raw string) bool { return rawHasVLESSPort(raw, "443") && rawHasVLESSPort(raw, "444") })

		removed := &e4PersonalDeliveryAgent{}
		status, body = f.request(t, true, http.MethodPut, "/api/product-access/assignments/"+assignmentID.String()+"/personal-source", map[string]any{
			"action": "revoke", "expectedVersion": 2,
		}, f.origin)
		if status != http.StatusOK || mapString(body, "status") != "queued" {
			t.Fatalf("revoke personal source: HTTP %d (%s)", status, responseError(body))
		}
		if err := app.ReconcilePersonalSources(f.ctx, f.pool, removed); err != nil {
			t.Fatalf("reconcile revoked personal source: %v", err)
		}
		if len(removed.removals) != 1 || removed.removals[0].userID != fixture.userA.String() || removed.removals[0].nodeID != fixture.node {
			t.Fatal("revoked personal source did not require one matching RemoveUser")
		}
		if removed.removals[0].revision <= recovery.grants[0].Revision {
			t.Fatal("RemoveUser did not fence recovered grant")
		}
		assertE4PersonalPolicy(t, f, fixture, squadID, assignmentID)
		_ = awaitRawSubscription(t, f, tokenA, func(raw string) bool {
			return !rawHasVLESSPort(raw, "443") && rawHasVLESSPort(raw, "444")
		})

		replacement := "/api/product-access/assignments/" + uuid.NewString()
		status, _ = f.request(t, true, http.MethodPut, replacement, map[string]any{
			"expectedVersion": 0, "productId": productID.String(), "userId": fixture.userA.String(), "denied": false, "revoked": false,
		}, f.origin)
		if status != http.StatusOK {
			t.Fatalf("create replacement assignment: HTTP %d", status)
		}
		status, _ = f.request(t, true, http.MethodPut, replacement+"/personal-source", map[string]any{
			"expectedVersion": 1, "action": "attach", "leaseId": lease.ID, "leaseVersion": lease.Version,
		}, f.origin)
		if status != http.StatusConflict {
			t.Fatal("replacement assignment reused a revoked lease")
		}
		replay := &e4PersonalDeliveryAgent{}
		if err := app.ReconcilePersonalSources(f.ctx, f.pool, replay); err != nil || len(replay.grants) != 0 || len(replay.removals) != 0 {
			t.Fatal("rejected replacement changed agent state")
		}
		_ = awaitRawSubscription(t, f, tokenA, func(raw string) bool { return !rawHasVLESSPort(raw, "443") && rawHasVLESSPort(raw, "444") })
	})
}

func readE4PersonalReceipt(t *testing.T, f productAccessOperator, fixture productAccessFixture) productaccess.PersonalReceipt {
	t.Helper()
	rows, err := productaccess.ListPersonalReceipts(f.ctx, f.pool)
	if err != nil {
		t.Fatal("read personal delivery receipts")
	}
	var got productaccess.PersonalReceipt
	for _, r := range rows {
		if r.UserID == fixture.userA && r.NodeID == fixture.node {
			if got.Revision != 0 {
				t.Fatal("ambiguous personal delivery receipt")
			}
			got = r
		}
	}
	if got.Revision <= 0 {
		t.Fatal("missing personal delivery receipt")
	}
	return got
}

func addE4PersonalSquadGrant(t *testing.T, f productAccessOperator, fixture productAccessFixture, productID uuid.UUID) uuid.UUID {
	t.Helper()
	squadID, assignmentID := uuid.New(), uuid.New()
	f.exec("INSERT INTO groups(id,name,updated_at) VALUES($1,'personal-delivery-squad',now())", squadID)
	f.exec("INSERT INTO group_members(group_id,user_id) VALUES($1,$2)", squadID, fixture.userA)
	f.exec("INSERT INTO group_profiles(group_id,profile_id) SELECT $1,profile_id FROM profile_node_bindings WHERE id=$2", squadID, fixture.bindingA)
	var profileCount int
	if err := f.pool.QueryRow(f.ctx, "SELECT count(*) FROM group_profiles WHERE group_id=$1", squadID).Scan(&profileCount); err != nil || profileCount != 1 {
		t.Fatal("personal delivery squad did not receive profile A")
	}
	f.cleanup(func() {
		_, _ = f.pool.Exec(context.Background(), "DELETE FROM panel.product_access_assignments WHERE id=$1", assignmentID)
		_, _ = f.pool.Exec(context.Background(), "DELETE FROM group_members WHERE group_id=$1", squadID)
		_, _ = f.pool.Exec(context.Background(), "DELETE FROM groups WHERE id=$1", squadID)
	})
	status, body := f.request(t, true, http.MethodPut, "/api/product-access/assignments/"+assignmentID.String(), map[string]any{
		"expectedVersion": 0, "productId": productID.String(), "squadId": squadID.String(), "denied": false, "revoked": false,
	}, f.origin)
	if status != http.StatusOK || mapString(body, "status") != "queued" {
		t.Fatalf("parallel user-A squad grant: HTTP %d (%s)", status, responseError(body))
	}
	return squadID
}

func moveE4BindingBToSeparateNode(t *testing.T, f productAccessOperator, fixture productAccessFixture) {
	t.Helper()
	node := uuid.New()
	f.exec(`INSERT INTO nodes(id,name,address,status,heartbeat_secret,last_inbound_sync_at,updated_at)
		VALUES($1,'product-access-node-b','127.0.0.1:2','online',decode('02','hex'),now(),now())`, node)
	f.exec("UPDATE profile_node_bindings SET node_id=$1 WHERE id=$2", node, fixture.bindingB)
	f.cleanup(func() {
		_, _ = f.pool.Exec(context.Background(), "UPDATE profile_node_bindings SET node_id=$1 WHERE id=$2", fixture.node, fixture.bindingB)
		_, _ = f.pool.Exec(context.Background(), "DELETE FROM nodes WHERE id=$1", node)
	})
}

func assertE4PersonalPolicy(t *testing.T, f productAccessOperator, fixture productAccessFixture, squadID, personalAssignment uuid.UUID) {
	t.Helper()
	tx, err := f.pool.BeginTx(f.ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
	if err != nil {
		t.Fatal("begin personal policy control")
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	policy, err := productaccess.Load(f.ctx, tx)
	if err != nil {
		t.Fatal("load personal policy control")
	}
	var profileID uuid.UUID
	if err := tx.QueryRow(f.ctx, "SELECT profile_id FROM profile_node_bindings WHERE id=$1", fixture.bindingA).Scan(&profileID); err != nil {
		t.Fatal("read profile A for policy control")
	}
	withoutPersonal := *policy
	withoutPersonal.Assignments = slices.DeleteFunc(slices.Clone(policy.Assignments), func(a productaccess.Assignment) bool { return a.ID == personalAssignment })
	if !withoutPersonal.AllowedFor(fixture.userA, fixture.bindingA, fixture.node, profileID, []uuid.UUID{squadID}, []uuid.UUID{squadID}, time.Now().UTC()) {
		t.Fatal("the exact profile-A squad did not grant A in the isolated policy copy")
	}
	if policy.AllowedFor(fixture.userA, fixture.bindingA, fixture.node, profileID, []uuid.UUID{squadID}, []uuid.UUID{squadID}, time.Now().UTC()) {
		t.Fatal("personal lease policy allowed a shared A fallback")
	}
}

type e4PersonalRemoval struct {
	nodeID   uuid.UUID
	userID   string
	revision int64
}

type e4PersonalDeliveryAgent struct {
	err       error
	removeErr error
	grants    []wire.PersonalSourceCommand
	removals  []e4PersonalRemoval
}

func (a *e4PersonalDeliveryAgent) ReconcilePersonalSource(_ context.Context, nodeID uuid.UUID, cmd wire.PersonalSourceCommand) error {
	if err := cmd.Validate(time.Now().UTC()); err != nil {
		return err
	}
	if nodeID == uuid.Nil {
		return errors.New("empty personal-source node")
	}
	a.grants = append(a.grants, cmd)
	return a.err
}

func (a *e4PersonalDeliveryAgent) RemoveUser(_ context.Context, nodeID uuid.UUID, userID string, revision int64) error {
	parsed, err := uuid.Parse(userID)
	if nodeID == uuid.Nil || err != nil || parsed == uuid.Nil || revision <= 0 {
		return errors.New("invalid personal-source removal")
	}
	a.removals = append(a.removals, e4PersonalRemoval{nodeID: nodeID, userID: userID, revision: revision})
	return a.removeErr
}

func assertPersonalDeliveryCommand(t *testing.T, cmd wire.PersonalSourceCommand, fixture productAccessFixture, localIP string) {
	t.Helper()
	if cmd.UserID != fixture.userA.String() || cmd.BindingID != fixture.bindingA.String() || cmd.LocalIP != localIP ||
		cmd.Revision <= 0 || cmd.LeaseVersion <= 0 || cmd.ExpiresAt <= time.Now().UTC().UnixMilli() ||
		cmd.ExpiresAt > time.Now().UTC().Add(120*time.Second).UnixMilli() {
		t.Fatal("personal-source command did not match the confirmed synthetic grant")
	}
	xray, xrayErr := uuid.Parse(cmd.XrayUUID)
	lease, leaseErr := uuid.Parse(cmd.LeaseID)
	if strings.Contains(cmd.XrayUUID, " ") || xrayErr != nil || xray == uuid.Nil || leaseErr != nil || lease == uuid.Nil {
		t.Fatal("personal-source command has invalid canonical identities")
	}
}

func prepareE4PersonalLease(t *testing.T, f productAccessOperator, fixture productAccessFixture, productID uuid.UUID) exitrights.Lease {
	t.Helper()
	now := time.Now().UTC()
	const local = "10.77.0.11"
	snapshot := wire.AddressSnapshot{
		Schema: 1, NodeID: fixture.node.String(), Generation: uuid.NewString(), Revision: "1",
		Routes: []wire.AddressRoute{},
		Addresses: []wire.AddressObservation{{
			ID: exitrights.StableAddressID(fixture.node, "eth0", local).String(), Interface: "eth0", LocalIP: local,
			PrefixLength: 24, Up: true, Kind: "host", Observations: []wire.AddressProbe{{Observer: "observer-a", PublicIP: "1.1.1.1", Status: "ok"}, {Observer: "observer-b", PublicIP: "1.1.1.1", Status: "ok"}},
		}},
	}
	inventory := addressinventory.New(f.pool)
	ticket, err := inventory.Begin(f.ctx, fixture.node)
	if err != nil || ticket <= 0 {
		t.Fatal("begin personal-source inventory")
	}
	snapshot.ObservedAt = nextSharedObservation(t, f, fixture.node, now)
	if saved, err := inventory.Save(f.ctx, fixture.node, ticket, snapshot, now); err != nil || !saved {
		t.Fatal("save personal-source inventory")
	}
	status, addresses, err := exitrights.AssessSnapshot(snapshot, now, addressinventory.MaxAge)
	if err != nil || status != exitrights.InventoryReady || len(addresses) != 1 || addresses[0].State != exitrights.AddressConfirmed {
		t.Fatal("synthetic personal source was not independently confirmed")
	}
	lease := personalSourceLease(t, f.ctx, exitrights.NewStore(f.pool), fixture, productID, addresses[0], now)
	f.cleanup(func() {
		_, _ = f.pool.Exec(context.Background(), "DELETE FROM panel.exit_leases WHERE id=$1 AND operation_key=$2", lease.ID, lease.OperationKey)
	})
	return lease
}
