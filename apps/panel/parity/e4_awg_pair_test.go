package parity_test

import (
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"
	panelapp "github.com/icecompany-tech/iceslab/apps/panel/internal/app"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/contract/addressinventory"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/exitrights"
	"github.com/jackc/pgx/v5"
)

// This stand compares the selected source addresses and the real subscription
// projection. It does not claim that an external observer saw either packet.
type peerVLESS struct {
	fixture    productAccessFixture
	assignment uuid.UUID
	lease      exitrights.Lease
	token      string
	revision   int64
}

func reservePeerVLESS(t *testing.T, f productAccessOperator, x productAccessFixture, node, awgProduct uuid.UUID, source exitrights.AddressAssessment, now time.Time) (exitrights.Lease, peerVLESS) {
	// A separate online Xray node keeps the ordinary 444 control alive
	// even when the AWG entry advertises only AmneziaWG.
	control := uuid.New()
	f.exec("INSERT INTO nodes(id,name,address,status,heartbeat_secret,last_inbound_sync_at,updated_at) VALUES($1,'fixture-pair-control','192.0.2.93:3333','online',decode(repeat('02',32),'hex'),now(),now())", control)
	f.exec("UPDATE profile_node_bindings SET node_id=$1 WHERE id=$2", control, x.bindingB)
	// The control subscriber shares both Xray bindings but has no AWG
	// grant. A legacy AWG allocation is deliberately absent for the owner.
	group := uuid.New()
	f.exec("INSERT INTO groups(id,name,updated_at) VALUES($1,'fixture-xray-control',now())", group)
	f.exec("INSERT INTO group_profiles(group_id,profile_id) SELECT $1,profile_id FROM profile_node_bindings WHERE id=ANY($2::uuid[])", group, []uuid.UUID{x.bindingA, x.bindingB})
	f.exec("UPDATE group_members SET group_id=$1 WHERE group_id=$2 AND user_id=$3", group, x.group, x.userB)
	f.cleanup(func() {
		f.exec("DELETE FROM group_members WHERE group_id=$1", group)
		f.exec("DELETE FROM group_profiles WHERE group_id=$1", group)
		f.exec("DELETE FROM groups WHERE id=$1", group)
	})
	x.node = node
	v := peerVLESS{fixture: x, assignment: uuid.New()}
	product := uuid.New()
	store := exitrights.NewStore(f.pool)
	vx := personalLeaseRequest(x, product, source, now, "xray")
	va := personalLeaseRequest(x, awgProduct, source, now, "amneziawg")
	xray, awg, err := store.ReservePair(f.ctx, vx, va)
	if err != nil || xray.ID == awg.ID {
		t.Fatalf("reserve protocol pair: %v", err)
	}
	awg = activatePersonalLease(t, f.ctx, store, awg, source, now)
	f.exec(`UPDATE users SET enabled_protocols='["xray","amneziawg"]'::jsonb WHERE id=$1`, x.userA)
	f.exec(`UPDATE nodes SET last_inbound_sync_at=now(),cores=COALESCE(cores,'{}'::jsonb) || '{"personalSourceV1":true}'::jsonb WHERE id=$1`, node)
	f.exec("UPDATE profile_node_bindings SET node_id=$1 WHERE id=$2", node, x.bindingA)
	f.exec("UPDATE hosts SET security_layer='none',address_override='127.0.0.1' WHERE binding_id=ANY($1::uuid[])", []uuid.UUID{x.bindingA, x.bindingB})
	f.exec(`UPDATE profiles p SET config='{"subprotocol":"vless","security":"none","securityLayer":"none","flow":""}'::jsonb
        FROM profile_node_bindings b WHERE b.profile_id=p.id AND b.id=ANY($1::uuid[])`, []uuid.UUID{x.bindingA, x.bindingB})
	if err := f.pool.QueryRow(f.ctx, "SELECT subscription_token FROM users WHERE id=$1", x.userA).Scan(&v.token); err != nil {
		t.Fatal("read pair owner")
	}
	if !f.login(t) {
		t.Fatal("paired admin login")
	}
	path := "/api/product-access/assignments/" + v.assignment.String()
	put := func(stage, path string, body map[string]any, want int) {
		t.Helper()
		code, result := f.request(t, true, http.MethodPut, path, body, f.origin)
		if code != want || (want == http.StatusOK && mapString(result, "status") != "queued") {
			t.Fatalf("paired %s status %d", stage, code)
		}
	}
	put("product", "/api/product-access/products/"+product.String(), map[string]any{"expectedVersion": 0, "bindingIds": []uuid.UUID{x.bindingA}}, http.StatusOK)
	put("grant", path, map[string]any{"expectedVersion": 0, "productId": product, "userId": x.userA, "denied": false, "revoked": false}, http.StatusOK)
	attach := func(l exitrights.Lease, status int) {
		t.Helper()
		put("attach", path+"/personal-source", map[string]any{"action": "attach", "expectedVersion": 1, "leaseId": l.ID, "leaseVersion": l.Version}, status)
	}
	attach(awg, http.StatusConflict)
	attach(xray, http.StatusConflict)
	v.lease = activatePersonalLease(t, f.ctx, store, xray, source, now)
	if v.lease.ExternalIP != awg.ExternalIP || v.lease.ExternalIP != source.PublicIP {
		t.Fatal("different paired address proofs")
	}
	attach(v.lease, http.StatusOK)
	v.await(t, f, false)
	return awg, v
}

func (v peerVLESS) await(t *testing.T, f productAccessOperator, visible bool) {
	t.Helper()
	raw := awaitRawSubscription(t, f, v.token, func(body string) bool {
		return rawHasVLESSPort(body, "444") && rawHasVLESSPort(body, "443") == visible
	})
	if visible {
		assertPublicRawVLESSBody(t, raw, v.fixture.userA, v.fixture.bindingA)
	}
}

func (v *peerVLESS) confirm(t *testing.T, f productAccessOperator, snat string) {
	t.Helper()
	agent := &e4PersonalDeliveryAgent{}
	if err := panelapp.ReconcilePersonalSources(f.ctx, f.pool, agent); err != nil || len(agent.grants) != 1 || len(agent.removals) != 0 {
		t.Fatal("paired Xray delivery missing")
	}
	cmd := agent.grants[0]
	assertPersonalDeliveryCommand(t, cmd, v.fixture, snat)
	if cmd.LeaseID != v.lease.ID || cmd.LeaseVersion != int64(v.lease.Version) {
		t.Fatal("Xray consumed another grant")
	}
	v.revision = cmd.Revision
	v.await(t, f, true)
	for _, user := range []uuid.UUID{v.fixture.userA, v.fixture.userB} {
		status, body := f.request(t, true, http.MethodGet, "/api/users/"+user.String()+"/endpoints", nil, f.origin)
		if status != http.StatusOK || endpointContainsPort(body, v.fixture.portA) || !endpointContainsPort(body, v.fixture.portB) {
			t.Fatalf("paired operator catalog status %d", status)
		}
	}
}

func (v peerVLESS) afterAWGWithdrawal(t *testing.T, f productAccessOperator) {
	t.Helper()
	r := readE4PersonalReceipt(t, f, v.fixture)
	if r.Pending || r.Revision != v.revision || r.LeaseID.String() != v.lease.ID || r.AssignmentID != v.assignment || r.BindingID != v.fixture.bindingA {
		t.Fatal("AWG withdrawal changed Xray proof")
	}
	v.await(t, f, true)
	v.revoke(t, f)
}

func (v peerVLESS) revoke(t *testing.T, f productAccessOperator) {
	v.revokeAt(t, f, 2)
}

func (v peerVLESS) revokeAt(t *testing.T, f productAccessOperator, version int64) {
	t.Helper()
	status, body := f.request(t, true, http.MethodPut, "/api/product-access/assignments/"+v.assignment.String()+"/personal-source",
		map[string]any{"action": "revoke", "expectedVersion": version}, f.origin)
	if status != http.StatusOK || mapString(body, "status") != "queued" {
		t.Fatal("revoke paired Xray")
	}
	agent := &e4PersonalDeliveryAgent{}
	if err := panelapp.ReconcilePersonalSources(f.ctx, f.pool, agent); err != nil || len(agent.grants) != 0 || len(agent.removals) != 1 {
		t.Fatal("paired Xray withdrawal missing")
	}
	removed := agent.removals[0]
	if removed.revision <= v.revision || removed.nodeID != v.fixture.node || removed.userID != v.fixture.userA.String() {
		t.Fatal("paired Xray withdrawal used wrong fence")
	}
	v.await(t, f, false)
}

// Exercise the inverse order separately from the config-only agent bridge:
// revoke the Xray grant first and re-read the independent AWG lease proof.
func TestE4PairedSourcePostgres(t *testing.T) {
	withE4SubscriptionRuntime(t, func(f productAccessOperator) {
		x := seedProductAccessFixture(t, f)
		node, product := uuid.New(), uuid.New()
		f.exec("INSERT INTO nodes(id,name,address,status,heartbeat_secret,updated_at) VALUES($1,'fixture-pair-exit','192.0.2.92:3333','online',decode(repeat('01',32),'hex'),now())", node)
		addr := seedBatchRecoveryInventory(t, f, node)[2]
		source := exitrights.AddressAssessment{ID: addr.ID.String(), PublicIP: addr.PublicIP, State: exitrights.AddressConfirmed}
		awg, v := reservePeerVLESS(t, f, x, node, product, source, time.Now().UTC())
		if awg.Product != product.String() || v.lease.Product == awg.Product {
			t.Fatal("paired lease products mismatch")
		}
		var controlToken string
		if err := f.pool.QueryRow(f.ctx, "SELECT subscription_token FROM users WHERE id=$1", x.userB).Scan(&controlToken); err != nil || controlToken == "" || controlToken == v.token {
			t.Fatal("missing independent control subscription")
		}
		checkSubscriptions := func(visible bool) {
			t.Helper()
			awaitRawSubscription(t, f, v.token, func(raw string) bool {
				return vlessWireScope(raw, x.userA, "127.0.0.1:444", "127.0.0.1:443", visible)
			})
			awaitRawSubscription(t, f, controlToken, func(raw string) bool {
				return vlessWireScope(raw, x.userB, "127.0.0.1:444", "127.0.0.1:443", false)
			})
		}

		// Both protocols must see the same inventory in one committed snapshot.
		// Each later checkpoint starts a fresh transaction to observe withdrawals.
		checkProofs := func(xrayLive, awgLive bool) {
			t.Helper()
			tx, err := f.pool.BeginTx(f.ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
			if err != nil {
				t.Fatal("begin paired proof")
			}
			defer func() { _ = tx.Rollback(f.ctx) }()
			now := time.Now().UTC()
			snapshot, err := addressinventory.New(tx).VerifiedSnapshot(f.ctx, node, now)
			if err != nil {
				t.Fatal("paired inventory")
			}
			for _, c := range []struct {
				lease  exitrights.Lease
				live   bool
				viaAWG bool
			}{{v.lease, xrayLive, false}, {awg, awgLive, true}} {
				for _, viaAWG := range []bool{false, true} {
					resolve := exitrights.ResolvePersonalSource
					if viaAWG {
						resolve = exitrights.ResolveAWGSource
					}
					for _, user := range []uuid.UUID{x.userA, x.userB} {
						l := c.lease
						got, err := resolve(f.ctx, tx, uuid.MustParse(l.ID), int64(l.Version), uuid.MustParse(l.Product), user, node, snapshot, now)
						if c.live && viaAWG == c.viaAWG && user == x.userA {
							if err != nil || got.AddressID != source.ID || got.LocalIP != addr.LocalIP || got.PublicIP != source.PublicIP || !got.ExpiresAt.Equal(l.ExpiresAt) {
								t.Fatalf("wrong paired address or deadline (AWG=%t)", viaAWG)
							}
						} else if !errors.Is(err, exitrights.ErrNoAccess) || got != (exitrights.PersonalSource{}) {
							t.Fatalf("expected denial (AWG=%t, crossed=%t, control=%t, live=%t)", viaAWG, viaAWG != c.viaAWG, user == x.userB, c.live)
						}
					}
				}
			}
		}
		checkSubscriptions(false)
		v.confirm(t, f, addr.LocalIP)
		checkSubscriptions(true)
		checkProofs(true, true)

		checkPairedLifecycle(t, f, &v, &awg, addr.LocalIP, checkProofs, checkSubscriptions)
		// Revoking the operator assignment hides VLESS. Withdraw the underlying
		// lease separately before checking the old proof against the store.
		v.revokeAt(t, f, 5)
		checkSubscriptions(false)
		checkProofs(true, true) // The assignment is gone, both underlying reservations still exist.
		withdraw := func(l exitrights.Lease) {
			t.Helper()
			next, err := exitrights.NewStore(f.pool).Revoke(f.ctx, exitrights.LeaseAction{
				LeaseID: l.ID, OperationKey: l.OperationKey, Version: l.Version,
			})
			if err != nil || next.State != exitrights.LeaseWithdrawing || next.Version != l.Version+1 {
				t.Fatal("paired lease withdrawal")
			}
		}
		withdraw(v.lease)
		checkProofs(false, true)
		checkSubscriptions(false)
		withdraw(awg)
		checkProofs(false, false)
		checkSubscriptions(false)
	})
}
