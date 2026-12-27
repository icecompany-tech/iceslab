package parity_test

import (
	"context"
	"crypto/ecdh"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"

	panelapp "github.com/icecompany-tech/iceslab/apps/panel/internal/app"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/render"
	fleet "github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/contract"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/awgdevices"
	wire "github.com/icecompany-tech/iceslab/packages/contract"
)

// TestE4AWGDeliveryPostgres drives the companion Linux config-only node.
// No private device key is persisted in PostgreSQL or sent to the node.
func TestE4AWGDeliveryPostgres(t *testing.T) {
	dir := os.Getenv("ICESLAB_E4_AWG_BRIDGE_DIR")
	if dir == "" {
		t.Skip("requires isolated AWG delivery runner")
	}
	root := validateE4BridgeDir(t, dir)
	real, err := filepath.EvalSymlinks(root)
	entries, listErr := os.ReadDir(root)
	if err != nil || real != root || listErr != nil || len(entries) != 0 {
		t.Fatal("expected empty private bridge")
	}
	withE4SubAndScheduler(t, true, func(f productAccessOperator) {
		x := seedProductAccessFixture(t, f)
		profile, binding := uuid.New(), uuid.New()
		target := awgdevices.Target{NodeID: x.node, BindingID: binding}
		relay, address := startE4PersonalRelay(t, filepath.Join(root, "agent.sock"))
		defer relay.close()
		f.exec("UPDATE nodes SET address=$1 WHERE id=$2", address, x.node)
		pki := greR2NewPKI(t)
		if _, err := f.pool.Exec(f.ctx, `INSERT INTO keygen_ca(id,cert_pem,private_key_pem,panel_client_cert_pem,panel_client_key_pem)
            VALUES(1,$1,'bridge',$2,$3)`, pki.ca.certPEM, pki.panel.certPEM, pki.panel.keyPEM); err != nil {
			t.Fatal("seed agent trust")
		}
		for name, value := range map[string]string{
			"ca.crt": pki.ca.certPEM, "server.crt": pki.agent.certPEM, "server.key": pki.agent.keyPEM,
			"client.crt": pki.panel.certPEM, "binding.id": binding.String(), "profile.id": profile.String(),
		} {
			writeE4BridgeFile(t, filepath.Join(root, name), value)
		}
		generation := os.Getenv("ICESLAB_E4_AWG_GENERATION")
		if generation != "" && generation != "1" && generation != "3" && generation != "dual" {
			t.Fatal("invalid AWG generation")
		}
		v3 := generation == "3"
		dual := generation == "dual"
		var profile3, binding3 uuid.UUID
		if dual {
			profile3, binding3 = uuid.New(), uuid.New()
			writeE4BridgeFile(t, filepath.Join(root, "profile3.id"), profile3.String())
			writeE4BridgeFile(t, filepath.Join(root, "binding3.id"), binding3.String())
		}
		var geometry []byte
		var protection string
		if v3 || dual {
			var key [32]byte
			rand.Read(key[:])
			protection = base64.StdEncoding.EncodeToString(key[:])
			geometry, err = json.Marshal(map[string]any{
				"mtu": 1376, "jc": 6, "jmin": 48, "jmax": 96, "s1": 24, "s2": 40, "s3": 18, "s4": 20,
				"h1": "111-121", "h2": "222", "h3": "333", "h4": "444",
				"i1": "<r 64>", "i2": "", "i3": "", "i4": "", "i5": "",
				"headerProtectionKey": protection, "contentPaddingAddition": "1-32", "rekeyAfterTime": "100-140", "rekeyTimeout": "5-8", "rejectAfterTime": "210-250", "keepaliveTimeout": "10-17", "maxHandshakeAttempts": "12-18", "randomTrailers": true,
			})
			if err != nil {
				t.Fatal("encode generation settings")
			}
			writeE4BridgeFile(t, filepath.Join(root, "geometry.json"), string(geometry))
		}
		writeE4BridgeMarker(t, filepath.Join(root, "setup"))
		waitE4BridgeMarker(t, filepath.Join(root, "ready"))
		serverKey, cfg := seedAWGInput(t, f, x, root, "server", profile, binding, 51820, "10.66.66.0/24", v3, geometry)
		f.exec(`UPDATE users SET enabled_protocols='["amneziawg"]'::jsonb WHERE id=$1`, x.userA)
		transport := fleet.NewUserTransport(fleet.NewNodes(f.pool))
		defer transport.CloseIdleConnections()
		store := awgdevices.NewStore(f.pool)
		agent := &observedAWGAgent{transport: transport}
		reserve := func(ip string) (awgdevices.Device, string) {
			key, err := ecdh.X25519().GenerateKey(rand.Reader)
			if err != nil {
				t.Fatal("create synthetic client")
			}
			v, err := store.Reserve(f.ctx, awgdevices.Reservation{
				Identity:  awgdevices.Identity{DeviceID: uuid.New(), OwnerID: x.userA, ProfileID: profile},
				PublicKey: base64.StdEncoding.EncodeToString(key.PublicKey().Bytes()), PeerIP: netip.MustParseAddr(ip),
			})
			if err != nil {
				t.Fatal("reserve synthetic client")
			}
			return v, base64.StdEncoding.EncodeToString(key.Bytes())
		}
		f.exec("UPDATE users SET telegram_id=$1 WHERE id=$2", syntheticTelegram, x.userA)
		owner := newOwnerSimulator(t, f, agent, target, profile, x.userA, syntheticTelegram)
		owner.endpoint.Generation3 = v3
		issue := func(v awgdevices.Device, secret string) string {
			t.Helper()
			return owner.exportDevice(t, v, secret, serverKey, protection, 51820)
		}
		refused := func(id awgdevices.Identity, wantCalls int) {
			t.Helper()
			calls := agent.calls
			d, err := store.ConfirmDevice(f.ctx, agent, target, id)
			if err == nil || d != (awgdevices.Device{}) || agent.calls != calls+wantCalls {
				t.Fatal("unexpected grant or command count")
			}
		}
		check := func(step string, devices ...awgdevices.Device) {
			t.Helper()
			writeE4BridgeMarker(t, filepath.Join(root, step))
			waitE4BridgeMarker(t, filepath.Join(root, step+".checked"))
			for _, device := range devices {
				blob, err := os.ReadFile(filepath.Join(root, step+"-"+device.PeerIP.String()))
				sum := sha256.Sum256([]byte(device.PublicKey))
				if err != nil || string(blob) != hex.EncodeToString(sum[:]) {
					t.Fatal("node peer does not match assigned address")
				}
			}
		}

		if dual {
			key3, _ := seedAWGInput(t, f, x, root, "server3", profile3, binding3, 51821, "10.77.77.0/24", true, geometry)
			second := newOwnerSimulator(t, f, agent, awgdevices.Target{NodeID: x.node, BindingID: binding3}, profile3, x.userA, syntheticTelegram)
			second.endpoint.Generation3 = true
			checkDualAWG(t, x, owner, second, serverKey, key3, protection, check)
			return
		}
		a, ka := reserve("10.66.66.2")
		refused(a.Identity, 0) // no squad grant
		grant := func() { f.exec("INSERT INTO group_profiles(group_id,profile_id) VALUES($1,$2)", x.group, profile) }
		deny := func() { f.exec("DELETE FROM group_profiles WHERE group_id=$1 AND profile_id=$2", x.group, profile) }
		grant()
		other := a.Identity
		other.OwnerID = x.userB
		refused(other, 0)
		// Invalid configuration with an unchanged binding ID must not be acknowledged.
		f.exec("UPDATE profile_node_bindings SET port=51821 WHERE id=$1", binding)
		refused(a.Identity, 2)
		f.exec("UPDATE profile_node_bindings SET port=51820 WHERE id=$1", binding)
		check("mismatch")
		// A correct port cannot compensate for the wrong server key.
		f.exec("UPDATE profiles SET config=jsonb_set(config,'{serverPublicKey}',to_jsonb($1::text)) WHERE id=$2", base64.StdEncoding.EncodeToString([]byte("synthetic-test-public-key-000000")), profile)
		refused(a.Identity, 2)
		f.exec("UPDATE profiles SET config=$1::jsonb WHERE id=$2", cfg, profile)
		if v3 {
			owner.geometryControls(t, a, geometry)
		}
		owner.controls(t, a, x.userB)
		invalidEndpoint := owner
		invalidEndpoint.endpoint.Host = netip.MustParseAddr("255.255.255.255")
		invalidEndpoint.call(t, owner.request(a), owner.pki.panel, 403, 0)
		invalidEndpoint.post(t, "reserve", owner.request(a), owner.pki.panel, 403, 0)
		installed := owner.routerExport(t, a, ka, serverKey, protection, 51820, nil)
		first := installed.Config
		// Simulate a change to the advertised address, keeping the same
		// node, keys, client address, UDP port and grant.
		moved := owner
		moved.endpoint.Host = netip.MustParseAddr("192.0.2.10")
		updated := moved.routerExport(t, a, ka, serverKey, protection, 51820, &installed)
		same := moved.routerExport(t, a, ka, serverKey, protection, 51820, &updated)
		restored := owner.routerExport(t, a, ka, serverKey, protection, 51820, &same)
		if installed.Action != "import" || updated.Action != "endpoint" || same.Action != "unchanged" || restored.Action != "endpoint" || restored.Config != first || updated.Config == first {
			t.Fatal("unexpected router profile refresh after address change")
		}
		old := agent.last
		check("first", a)
		// A successful application with a lost ACK requires a higher empty set.
		agent.after = func() error { return context.DeadlineExceeded }
		refused(a.Identity, 2)
		check("timeout")
		// Drop the withdrawal ACK too. A new store must resume exactly that
		// withdrawal before accepting another grant.
		agent.after = func() error {
			deny()
			agent.after = func() error { return context.DeadlineExceeded }
			return nil
		}
		refused(a.Identity, 2)
		check("denied")
		pending := agent.last.Version
		if len(agent.last.Devices) != 0 {
			t.Fatal("no agent withdrawal on grant loss")
		}
		refused(a.Identity, 0)
		grant()
		store = awgdevices.NewStore(f.pool)
		refused(a.Identity, 0)
		if err := store.RetryWithdrawals(f.ctx, agent); err != nil || agent.last.Version != pending || len(agent.last.Devices) != 0 {
			t.Fatal("pending withdrawal was not replayed")
		}
		calls := agent.calls
		if err := store.RetryWithdrawals(f.ctx, agent); err != nil || agent.calls != calls {
			t.Fatal("completed withdrawal replayed")
		}
		// Simulate a process stop after durably claiming a delivery. Only an
		// abandoned claim is eligible for recovery. Its late packet is fenced.
		f.exec("WITH marker AS MATERIALIZED (SELECT set_config('iceslab.awg_owner_writer','v1',true)) UPDATE panel.awg_deliveries SET phase='applying',revision=revision+1 FROM marker WHERE binding_id=$1", binding)
		if err := store.RetryWithdrawals(f.ctx, agent); err != nil || agent.calls != calls {
			t.Fatal("fresh apply incorrectly expired")
		}
		f.exec("UPDATE panel.awg_deliveries SET touched_at=now()-interval '3 minutes' WHERE binding_id=$1", binding)
		if err := store.RetryWithdrawals(f.ctx, agent); err != nil || agent.calls != calls+1 || agent.last.Version != pending+2 || len(agent.last.Devices) != 0 {
			t.Fatal("abandoned apply not fenced")
		}
		old.Version = pending + 1
		if err := transport.ReconcileAWGDevices(f.ctx, x.node, old); !errors.Is(err, fleet.ErrAgentAWGDevicesStale) {
			t.Fatal("abandoned grant was not fenced")
		}
		b, kb := reserve("10.66.66.3")
		if issue(a, ka) != first {
			t.Fatal("re-issuing A changed the confirmed device")
		}
		check("a-reissue", a)
		second := issue(b, kb)
		if first == second || strings.Contains(second, ka) || strings.Contains(first, kb) {
			t.Fatal("client credentials crossed devices")
		}
		check("both", a, b)
		duringReduction, afterReduction := exerciseAWGPeerRoutes(t, f, x, target, a, b, agent.last.Version)
		if err := transport.ReconcileAWGDevices(f.ctx, x.node, old); !errors.Is(err, fleet.ErrAgentAWGDevicesStale) {
			t.Fatal("late set accepted or stale response missing")
		}
		// Revoke A while its successful reply is in flight. The surviving B
		// must be re-confirmed against the new complete set.
		agent.after = func() error {
			duringReduction(func() {
				if _, err := store.Revoke(f.ctx, a.Identity, a.Revision); err != nil {
					t.Fatal("revoke first device")
				}
			})
			return nil
		}
		refused(b.Identity, 2)
		check("preserved", b)
		afterReduction(agent.last.Version)
		refused(a.Identity, 0)
		if issue(b, kb) != second {
			t.Fatal("surviving profile changed")
		}
		check("second", b)
		// The address allocator must skip revoked A, active B and a legacy
		// allocation on the same profile. The caller cannot choose the IP.
		legacyID := uuid.New()
		f.exec("INSERT INTO amneziawg_peers (id,profile_id,user_id,ip) VALUES ($1,$2,$3,'10.66.66.4')", legacyID, profile, x.userB)
		protectedOwner := owner
		var randomKey [32]byte
		if _, err := rand.Read(randomKey[:]); err != nil {
			t.Fatal("generate synthetic PSK")
		}
		protectedOwner.localPSK = base64.StdEncoding.EncodeToString(randomKey[:])
		d, kd := protectedOwner.reserve(t, x.userA, "10.66.66.5")
		// Emulate the external secret store. Only the commitment travels
		// through the owner handler, SQL and the panel-to-agent snapshot.
		pskFile := filepath.Join(root, fmt.Sprintf("psk-%x", sha256.Sum256([]byte(d.PublicKey))))
		writeE4BridgeFile(t, pskFile, protectedOwner.localPSK)
		for _, action := range []string{"reserve", "issue"} {
			unpinned := owner.request(d)
			delete(unpinned, "pskSha256")
			owner.post(t, action, unpinned, owner.pki.panel, 409, 0)
			unpinned["pskSha256"] = strings.Repeat("a", 64)
			owner.post(t, action, unpinned, owner.pki.panel, 409, 0)
			unpinned["psk"] = "forbidden"
			owner.post(t, action, unpinned, owner.pki.panel, 400, 0)
		}
		f.exec("DELETE FROM amneziawg_peers WHERE id=$1", legacyID)
		protectedConfig := protectedOwner.exportDevice(t, d, kd, serverKey, protection, 51820)
		if strings.Count(protectedConfig, "PresharedKey = ") != 1 || !strings.Contains(protectedConfig, "\nPresharedKey = "+protectedOwner.localPSK+"\n") || strings.Contains(second, "PresharedKey") {
			t.Fatal("unexpected client PSK isolation")
		}
		check("bd", b, d)
		// A pooled connection must not retain the new writer marker after
		// the grant commits. A legacy worker must not narrow this roster.
		_, claimErr := f.pool.Exec(f.ctx, `UPDATE panel.awg_deliveries SET phase='applying',
        revision=revision+1, applying_device=NULL WHERE binding_id=$1 AND owner_id=$2 AND phase='active'`, binding, x.userA)
		var refusal *pgconn.PgError
		if !errors.As(claimErr, &refusal) || refusal.Code != "55000" {
			t.Fatal("legacy reduction not fenced")
		}
		if err := os.Remove(pskFile); err != nil {
			t.Fatal("remove test key")
		}
		lostKey := d
		lostKey.PSKSHA256 = ""
		invalidEndpoint.revokeOnly(t, lostKey)
		owner.call(t, owner.request(d), owner.pki.panel, 409, 0)
		// Accepted only queues the removal. The next real worker must narrow B+D to B.
		before := agent.calls
		if err := panelapp.ReconcileAWGDevices(f.ctx, f.pool, agent); err != nil || agent.calls != before+1 {
			t.Fatal("owner reduction did not reach the agent")
		}
		check("owner-revoked", b)
		// Hold back the successful acknowledgement as if the issuing worker
		// stopped. Reconcile from another store before releasing the late ACK.
		e, _ := reserve("10.66.66.6")
		agent.after = func() error {
			check("pending-be", b, e)
			owner.revoke(t, e)
			if err := panelapp.ReconcileAWGDevices(f.ctx, f.pool, agent); err != nil {
				t.Fatal("urgent pending reduction failed")
			}
			check("pending-removed", b)
			return nil
		}
		refused(e.Identity, 2)
		if len(agent.last.Devices) != 1 || agent.last.Devices[0].DeviceID != b.DeviceID.String() {
			t.Fatal("late response rolled back urgent removal")
		}
		c, kc := owner.reserve(t, x.userA, "10.66.66.4")
		third := issue(c, kc)
		if third == second {
			t.Fatal("synthetic device credentials crossed reservations")
		}
		check("bc", b, c)
		deny()
		f.exec("UPDATE panel.awg_deliveries SET next_check_at='epoch' WHERE binding_id=$1", binding)
		callsBeforeFullWithdrawal := agent.calls
		if err := panelapp.ReconcileAWGDevices(f.ctx, f.pool, agent); err != nil {
			t.Fatal("full background AWG rights reconciliation failed")
		}
		if agent.calls != callsBeforeFullWithdrawal+1 || len(agent.last.Devices) != 0 {
			t.Fatal("full rights loss did not send exactly one empty set")
		}
		check("all-withdrawn")
		owner.post(t, "reserve", owner.request(b), owner.pki.panel, 409, 0)
		grant()
		if issue(b, kb) != second {
			t.Fatal("explicit B issue changed after full withdrawal")
		}
		check("one-reissued", b)
		if _, err := store.Revoke(f.ctx, c.Identity, c.Revision); err != nil {
			t.Fatal("revoke unreturned second device")
		}
		// A background loss of the squad grant must withdraw the durable
		// delivery, while a later grant remains an explicit operator action.
		deny()
		f.exec("UPDATE panel.awg_deliveries SET next_check_at='epoch' WHERE binding_id=$1", binding)
		callsBeforeBackground := agent.calls
		if err := panelapp.ReconcileAWGDevices(f.ctx, f.pool, agent); err != nil {
			t.Fatal("background AWG rights reconciliation failed")
		}
		if agent.calls != callsBeforeBackground+1 || len(agent.last.Devices) != 0 {
			t.Fatal("background rights loss did not send exactly one empty set")
		}
		check("background")
		grant()
		callsAfterWithdrawal := agent.calls
		if err := panelapp.ReconcileAWGDevices(f.ctx, f.pool, agent); err != nil {
			t.Fatal("repeat background AWG reconciliation failed")
		}
		if agent.calls != callsAfterWithdrawal {
			t.Fatal("repeat reconciliation restored access without an explicit issue")
		}
		if issue(b, kb) != second {
			t.Fatal("explicit re-issue changed the surviving device")
		}
		check("restored", b)
		deny()
		owner.revoke(t, b)
		if err := panelapp.ReconcileAWGDevices(f.ctx, f.pool, agent); err != nil {
			t.Fatal("empty withdrawal after access loss failed")
		}
		refused(b.Identity, 0)
		owner.call(t, owner.request(b), owner.pki.panel, 409, 0)
		check("empty")
		grant()
		fresh, _ := owner.reserve(t, x.userA, "10.66.66.7")
		owner.relinkDuringACK(t, fresh)
		check("relink-empty")
		// Exercise the operator's public edit path independently of the
		// direct SQL race above. Even a temporary disconnect invalidates
		// the earlier association, with no automatic return of its peers.
		active, _ := owner.reserve(t, x.userA, "10.66.66.8")
		owner.issue(t, active, 51820)
		check("linked-active", active)
		beforeEdit := agent.calls
		edit := func(value any) {
			t.Helper()
			status, _ := f.request(t, true, "PUT", "/api/users/"+x.userA.String(),
				map[string]any{"telegramId": value}, f.origin)
			if status != 200 {
				t.Fatalf("operator relink failed with status %d", status)
			}
		}
		path := "/api/users/" + x.userA.String()
		clearLink := map[string]any{"telegramId": nil}
		if status, _ := f.request(t, false, "PUT", path, clearLink, f.origin); status != 401 {
			t.Fatalf("anonymous relink status %d", status)
		}
		f.login(t)
		if status, _ := f.request(t, true, "PUT", path, clearLink, "https://foreign.example.test"); status != 403 {
			t.Fatalf("foreign relink status %d", status)
		}
		edit(syntheticTelegram)
		if owner.ownerVersion(t, x.userA, syntheticTelegram) != owner.version {
			t.Fatal("same Telegram ID invalidated an active owner")
		}
		edit(nil)
		owner.call(t, owner.request(active), owner.pki.panel, 409, 0)
		edit(syntheticTelegram)
		if owner.ownerVersion(t, x.userA, syntheticTelegram) != owner.version+2 {
			t.Fatal("operator clear and restore did not fence both transitions")
		}
		owner.call(t, owner.request(active), owner.pki.panel, 409, 0)
		f.exec("UPDATE panel.awg_deliveries SET next_check_at='epoch' WHERE binding_id=$1", binding)
		if err := panelapp.ReconcileAWGDevices(f.ctx, f.pool, agent); err != nil || agent.calls != beforeEdit+1 || len(agent.last.Devices) != 0 {
			t.Fatal("operator relink did not withdraw active peer")
		}
		check("unlinked-empty")
		owner.processLifecycle(t, serverKey, protection, check)
	})
}

// Run a concurrent change between receipt verification and the fresh grant read.
type observedAWGAgent struct {
	transport *fleet.UserTransport
	calls     int
	acks      int
	emptyAcks int
	last      wire.AWGDeviceSnapshot
	after     func() error
}

func (a *observedAWGAgent) ReconcileAWGDevices(ctx context.Context, id uuid.UUID, cmd wire.AWGDeviceSnapshot) error {
	a.calls++
	if err := a.transport.ReconcileAWGDevices(ctx, id, cmd); err != nil {
		return err
	}
	a.acks++
	if len(cmd.Devices) == 0 {
		a.emptyAcks++
	}
	a.last = cmd
	if a.after != nil {
		hook := a.after
		a.after = nil
		return hook()
	}
	return nil
}

func seedAWGInput(t *testing.T, f productAccessOperator, x productAccessFixture, root, name string, profile, binding uuid.UUID, port int, subnet string, v3 bool, geometry []byte) (string, string) {
	t.Helper()
	serverKey, err := os.ReadFile(filepath.Join(root, name+".pub"))
	decoded, decodeErr := base64.StdEncoding.Strict().DecodeString(string(serverKey))
	if err != nil || decodeErr != nil || len(decoded) != 32 || len(serverKey) != 44 {
		t.Fatal("invalid test node public key")
	}
	cfg := fmt.Sprintf(`{"serverPublicKey":%q,"subnet":%q,"obfuscation":{"jc":4,"jmin":40,"jmax":70,"s1":72,"s2":56,"s3":32,"s4":16,"h1":100,"h2":200,"h3":300,"h4":400}}`, string(serverKey), subnet)
	f.cleanup(func() {
		f.exec("DELETE FROM hosts WHERE binding_id=$1", binding)
		f.exec("DELETE FROM profile_node_bindings WHERE id=$1", binding)
		f.exec("DELETE FROM group_profiles WHERE profile_id=$1", profile)
		f.exec("DELETE FROM profiles WHERE id=$1", profile)
	})
	f.exec("INSERT INTO profiles(id,name,protocol,config) VALUES($1,$3,'amneziawg',$2::jsonb)", profile, cfg, name)
	if v3 {
		f.exec("UPDATE profiles SET awg_protocol=3 WHERE id=$1", profile)
		f.exec("UPDATE nodes SET protocol='amneziawg', intended_engines=ARRAY['amneziawg'], awg3_geometry=$1::jsonb,cores=$2::jsonb WHERE id=$3", string(geometry), ownerCore3, x.node)
	}
	f.exec("INSERT INTO profile_node_bindings(id,profile_id,node_id,port,transport) VALUES($1,$2,$3,$4,'udp')", binding, profile, x.node, port)
	f.exec("INSERT INTO hosts(id,binding_id,remark,updated_at) VALUES($1,$2,$3,now())", uuid.New(), binding, name)
	return string(serverKey), cfg
}

func (owner ownerSimulator) exportDevice(t *testing.T, v awgdevices.Device, secret, serverKey, protection string, port int) string {
	t.Helper()
	return owner.routerExport(t, v, secret, serverKey, protection, port, nil).Config
}

func (owner ownerSimulator) routerExport(t *testing.T, v awgdevices.Device, secret, serverKey, protection string, port int, previous *render.AWGRouterProfile) render.AWGRouterProfile {
	t.Helper()
	return owner.renderIssued(t, v, secret, serverKey, protection, port, previous, owner.issue(t, v, port))
}

func (owner ownerSimulator) renderIssued(t *testing.T, v awgdevices.Device, secret, serverKey, protection string, port int, previous *render.AWGRouterProfile, params []byte) render.AWGRouterProfile {
	t.Helper()
	v3 := owner.endpoint.Generation3
	var received struct {
		Host, PublicKey, IP, PSKSHA256 string
		DeviceID, BindingID            uuid.UUID
		DeliveryRevision               int64
		Port                           int
	}
	if json.Unmarshal(params, &received) != nil {
		t.Fatal("decode device parameters")
	}
	if received.PSKSHA256 != v.PSKSHA256 || (owner.localPSK != "" && strings.Contains(string(params), owner.localPSK)) {
		t.Fatal("unexpected owner PSK commitment or material")
	}
	client := render.AWGClient{PSKSHA256: received.PSKSHA256, PresharedKey: owner.localPSK, Generation3: v3, Profile: render.ParseAWGProfile(params, v3), Host: received.Host, Port: received.Port, Name: "E4", PrivateKey: secret, IP: received.IP}
	version := render.AWGRouterVersion{DeviceID: received.DeviceID, BindingID: received.BindingID, Revision: received.DeliveryRevision}
	profile, err := client.RouterProfile(received.PublicKey, version, previous)
	if err != nil {
		t.Fatal("router profile rejected before export")
	}
	conf, png := profile.Config, profile.QR
	if len(png) < 8 || string(png[:8]) != "\x89PNG\r\n\x1a\n" || !strings.Contains(conf, "Address = "+client.IP+"/32\n") || !strings.Contains(conf, "PrivateKey = "+secret+"\n") ||
		!strings.Contains(conf, "PublicKey = "+serverKey+"\n") || !strings.Contains(conf, fmt.Sprintf("Endpoint = %s:%d\nPersistentKeepalive = 25\n", owner.endpoint.Host, port)) {
		t.Fatal("client profile does not match the acknowledged device")
	}
	if v3 {
		for _, line := range []string{"MTU = 1376", "H1 = 111-121", "HeaderProtectionKey = " + protection, "RandomTrailers = on", "RekeyAfterTime = 100-140"} {
			if !strings.Contains(conf, "\n"+line+"\n") {
				t.Fatal("incomplete generation 3 client profile")
			}
		}
	} else if strings.Contains(conf, "HeaderProtectionKey") {
		t.Fatal("unexpected 3.1 material on generation 1")
	}
	return profile
}

// The same account has two independent grants on one node. A valid
// withdrawal for one interface must leave the other device untouched.
func checkDualAWG(t *testing.T, x productAccessFixture, one, three ownerSimulator, key1, key3, protection string, check func(string, ...awgdevices.Device)) {
	t.Helper()
	f, agent := one.f, one.agent
	if key1 == key3 || one.endpoint.Target.NodeID != three.endpoint.Target.NodeID || agent != three.agent {
		t.Fatal("expected distinct keys on one shared node")
	}
	grant := func(s ownerSimulator) {
		f.exec("INSERT INTO group_profiles(group_id,profile_id) VALUES($1,$2)", x.group, s.endpoint.ProfileID)
	}
	grant(one)
	a, ka := one.reserve(t, x.userA, "10.66.66.2")
	conf1 := one.exportDevice(t, a, ka, key1, "", 51820)
	check("dual-first", a)
	grant(three)
	b, kb := three.reserve(t, x.userA, "10.77.77.2")
	conf3 := three.exportDevice(t, b, kb, key3, protection, 51821)
	if a.DeviceID == b.DeviceID || a.PublicKey == b.PublicKey || strings.Contains(conf1, kb) || strings.Contains(conf3, ka) {
		t.Fatal("device material crossed AWG inputs")
	}
	check("dual-both", a, b)
	// A receipt for one interface must not advance the other ledger.
	revision := func(s ownerSimulator, v awgdevices.Device, active bool) int64 {
		t.Helper()
		var rev int64
		var ok bool
		err := f.pool.QueryRow(f.ctx, `SELECT revision,
           CASE WHEN $5 THEN phase='active' AND confirmed_devices=ARRAY[$6::uuid] AND length(binding_digest)=64
           ELSE phase='withdrawn' AND cardinality(confirmed_devices)=0 END
           FROM panel.awg_deliveries WHERE owner_id=$1 AND node_id=$2 AND binding_id=$3 AND profile_id=$4`, x.userA, x.node, s.endpoint.Target.BindingID, s.endpoint.ProfileID, active, v.DeviceID).Scan(&rev, &ok)
		if err != nil || !ok || rev < 1 {
			t.Fatal("incorrect AWG delivery state")
		}
		return rev
	}
	initial1, initial3 := revision(one, a, true), revision(three, b, true)
	one.call(t, one.request(b), one.pki.panel, 409, 0)
	three.call(t, three.request(a), three.pki.panel, 409, 0)
	for _, pair := range [][2]ownerSimulator{{one, three}, {three, one}} {
		crossed := wire.AWGDeviceSnapshot{UserID: x.userA.String(), ProfileID: pair[0].endpoint.ProfileID.String(), BindingID: pair[1].endpoint.Target.BindingID.String(), Version: 100, Devices: []wire.AWGDevice{}}
		if err := agent.transport.ReconcileAWGDevices(f.ctx, x.node, crossed); !errors.Is(err, fleet.ErrAgentUnconfirmed) || errors.Is(err, fleet.ErrAgentAWGDevicesStale) {
			t.Fatal("crossed AWG profile and binding were not refused")
		}
	}
	check("dual-preserved", a, b)
	withdraw := func(s ownerSimulator, v awgdevices.Device) {
		t.Helper()
		s.revoke(t, v)
		before := agent.calls
		if err := panelapp.ReconcileAWGDevices(f.ctx, f.pool, agent); err != nil || agent.calls != before+1 || agent.last.BindingID != s.endpoint.Target.BindingID.String() || agent.last.ProfileID != s.endpoint.ProfileID.String() || len(agent.last.Devices) != 0 {
			t.Fatal("unexpected scope for single-input removal")
		}
	}
	withdraw(one, a)
	check("dual-v3", b)
	if revision(one, a, false) <= initial1 || revision(three, b, true) != initial3 {
		t.Fatal("withdrawal affected the wrong delivery revision")
	}
	before := agent.calls
	if err := panelapp.ReconcileAWGDevices(f.ctx, f.pool, agent); err != nil || agent.calls != before {
		t.Fatal("repeat reconciliation changed an input")
	}
	if three.exportDevice(t, b, kb, key3, protection, 51821) != conf3 {
		t.Fatal("surviving client profile changed")
	}
	withdraw(three, b)
	check("empty")
	revision(one, a, false)
	revision(three, b, false)
}
