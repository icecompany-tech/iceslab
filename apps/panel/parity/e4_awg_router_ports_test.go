package parity_test

import (
	"encoding/json"
	"errors"
	"maps"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/panel/awgowner"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/awgdevices"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/awgports"
)

// The owner process uses its own panel-to-exit transport. The exit ledger
// expects two independent permit reads here, before the operator withdrawal.
func checkRouterPortExport(t *testing.T, f productAccessOperator, p awgports.Publication, withdraw func(int)) {
	t.Helper()
	r, proof := p.Request, p.Proof
	target := awgdevices.Target{NodeID: proof.EntryNodeID, BindingID: proof.BindingID}
	s := newOwnerSimulator(t, f, &observedAWGAgent{}, target, proof.ProfileID, proof.OwnerID, syntheticTelegram)
	actor := awgowner.Account{OwnerID: proof.OwnerID, TelegramID: syntheticTelegram}
	d := awgowner.Device{ID: r.DeviceID, Revision: r.DeviceRevision}
	if f.pool.QueryRow(f.ctx, "SELECT public_key,psk_sha256 FROM panel.awg_devices WHERE device_id=$1 AND owner_id=$2 AND NOT revoked", d.ID, actor.OwnerID).Scan(&d.PublicKey, &d.PSKSHA256) != nil {
		t.Fatal("router device")
	}
	s.withProcess(t, func(proc ownerProcess) {
		const path = "/v1/awg/router-ports"
		body := map[string]any{"operationId": uuid.New(), "ownerVersion": s.version, "ownerId": actor.OwnerID, "telegramId": actor.TelegramID, "deviceId": d.ID, "publicKey": d.PublicKey, "issuedAt": ownerFixtureTime(), "bindingId": target.BindingID, "generation": 1, "expectedRevision": d.Revision, "deliveryRevision": r.DeliveryRevision}
		if d.PSKSHA256 != "" {
			body["pskSha256"] = d.PSKSHA256
		}
		for field, bad := range map[string]any{"ownerId": uuid.New(), "telegramId": syntheticTelegram + 1, "bindingId": uuid.New(), "generation": 3, "expectedRevision": d.Revision + 1, "deliveryRevision": r.DeliveryRevision + 1, "issuedAt": time.Now().Unix() - 60, "ownerVersion": s.version + 1, "publicKey": strings.Repeat("A", 44)} {
			wrong := maps.Clone(body)
			wrong[field] = bad
			wrong["operationId"] = uuid.New()
			proc.post(t, path, wrong, 409)
		}
		router := os.Getenv("ICESLAB_E4_PORT_ROUTER") == "1"
		if router {
			// Exercise a valid, confirmed device of the same owner, not a
			// malformed identity. Only the first device has port grants.
			var other awgowner.Device
			err := f.pool.QueryRow(f.ctx, `SELECT d.device_id,d.public_key,d.revision
FROM panel.awg_devices d JOIN panel.awg_deliveries a USING(owner_id,profile_id)
WHERE d.owner_id=$1 AND d.profile_id=$2 AND a.binding_id=$3 AND a.node_id=$4
  AND a.revision=$5 AND a.phase='active' AND cardinality(a.confirmed_devices)=2
  AND $6=ANY(a.confirmed_devices) AND d.device_id=ANY(a.confirmed_devices)
  AND d.peer_ip='10.66.66.3'::inet AND NOT d.revoked AND d.psk_sha256=''
  AND d.owner_version=$7`, actor.OwnerID, proof.ProfileID, target.BindingID, target.NodeID,
				r.DeliveryRevision, d.ID, s.version).Scan(&other.ID, &other.PublicKey, &other.Revision)
			if err != nil || other.ID == d.ID || other.PublicKey == d.PublicKey {
				t.Fatal("expected two confirmed router devices")
			}
			neighbor := maps.Clone(body)
			neighbor["deviceId"], neighbor["publicKey"], neighbor["expectedRevision"] = other.ID, other.PublicKey, other.Revision
			neighbor["operationId"], neighbor["issuedAt"] = uuid.New(), ownerFixtureTime()
			delete(neighbor, "pskSha256")
			proc.post(t, path, neighbor, 409)
		}
		ask := func() (awgowner.Prompt, awgowner.Result, error) {
			t.Helper()
			prompt, err := proc.bot.PrepareRouterPorts(f.ctx, actor, d, r.DeliveryRevision)
			if err != nil || prompt.DeliveryRevision != r.DeliveryRevision || prompt.Action != awgowner.RouterPorts {
				t.Fatal("router approval")
			}
			result, err := proc.bot.Confirm(f.ctx, actor, prompt.CallbackData())
			return prompt, result, err
		}
		prompt, result, err := ask()
		if router {
			if err != nil || result.DeliveryRevision != r.DeliveryRevision {
				t.Fatal("router owner receipt")
			}
			plan, e := result.MiniUPnPD(awgowner.RouterNetwork{Tunnel: "awg0", Inside: "lan0", Peer: proof.PeerIP, Client: netip.MustParseAddr("192.168.10.2"), LAN: netip.MustParsePrefix("192.168.10.1/24")})
			if e != nil || plan.ValidUntil.Unix() != proof.RouteDeadline.Unix() || !strings.Contains(plan.Config, "ext_ip="+proof.PublicIP.String()+"\n") {
				t.Fatal("router owner plan")
			}
			raw, e := json.Marshal([]any{plan.Config, plan.Firewall, plan.Withdraw, plan.ValidUntil.Unix()})
			if e != nil {
				t.Fatal("router plan encoding")
			}
			dir := validateE4BridgeDir(t, os.Getenv("ICESLAB_E4_PORT_BRIDGE"))
			writeTunnelProfiles(t, dir, map[string]string{"owner.plan": string(raw)})
			writeE4BridgeMarker(t, filepath.Join(dir, "owner.ready"))
			waitE4BridgeMarker(t, filepath.Join(dir, "router.probed"))
		} else if os.Getenv("ICESLAB_E4_PORT_EXPORT_LOSS") == "1" {
			if !errors.Is(err, awgowner.ErrConflict) || result != (awgowner.Result{}) {
				t.Fatal("router export after permit loss")
			}
			var active bool
			if f.pool.QueryRow(f.ctx, "SELECT phase='active' AND revision=3 FROM panel.awg_port_reservations WHERE id=$1", r.ID).Scan(&active) != nil || !active {
				t.Fatal("unexpected panel transition during permit loss")
			}
		} else {
			if err != nil {
				t.Fatalf("router confirmation: %v", err)
			}
			out, err := result.MiniUPnP()
			if err != nil || !out.TrustedLANOnly || out.ExternalIP != proof.PublicIP || !out.ValidUntil.After(time.Now()) || out.ValidUntil.Unix() != proof.RouteDeadline.Unix() || len(out.Ranges) != 1 || out.Ranges[0] != (awgowner.PortRange{Transport: "tcp", First: 24011, Last: 24012, PeerFirst: 31011}) {
				t.Fatal("router export scope")
			}
		}
		if _, err = proc.bot.Confirm(f.ctx, actor, prompt.CallbackData()); !errors.Is(err, awgowner.ErrApproval) {
			t.Fatal("repeated approval")
		}
		body["operationId"] = prompt.OperationID
		body["issuedAt"] = prompt.ExpiresAt.Unix() - 60
		proc.post(t, path, body, 409)
		withdraw(0)
		if router {
			withdraw(1)
		}
		// In the normal case the exit permit is still present. The durable withdrawal alone
		// must suppress a new export, including the unconfirmed UDP sibling.
		_, denied, err := ask()
		if !errors.Is(err, awgowner.ErrConflict) || denied != (awgowner.Result{}) {
			t.Fatal("router parameters after revoke")
		}
	})
}
