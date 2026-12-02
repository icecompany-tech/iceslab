package snapshot_test

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/mirror"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/render"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/snapshot"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/contract"
)

func TestShadowsocksEffectiveConfigProjection(t *testing.T) {
	ctx, tx, exec := projectionTables(t)
	node, profile, binding, host := uuid.New(), uuid.New(), uuid.New(), uuid.New()
	exec(`INSERT INTO nodes(id,name,address,status) VALUES ($1,'Node','node.example:1234','online')`, node)
	exec(`INSERT INTO profiles(id,protocol,enabled,config) VALUES ($1,'shadowsocks',true,'{"method":"2022-blake3-aes-128-gcm","serverPsk":"fixture-psk","extra":"fixture-private"}')`, profile)
	exec(`INSERT INTO profile_node_bindings(id,profile_id,node_id,enabled,port,public_port,public_host,overrides) VALUES ($1,$2,$3,true,9443,443,'binding.example','null'::jsonb)`, binding, profile, node)
	exec(`INSERT INTO hosts(id,binding_id,remark,enabled,address_override,is_hidden,allow_insecure) VALUES ($1,$2,'Default',true,'front.example',false,false)`, host, binding)
	check := func(method, psk string) {
		t.Helper()
		rows, err := snapshot.ReadDirectHosts(ctx, tx)
		if err != nil || len(rows) != 1 {
			t.Fatalf("rows=%d err=%v", len(rows), err)
		}
		h := rows[0]
		if h.Kind != "unsupported" || h.Hysteria != nil || h.CascadeID != "" || h.ChainGate != "" {
			t.Fatal("unexpected wire kind or routing metadata")
		}
		if method == "" {
			if h.Shadowsocks != nil {
				t.Fatal("malformed settings projected")
			}
		} else if h.Shadowsocks == nil || h.Shadowsocks.Method != method || h.Shadowsocks.ServerPSK != psk ||
			h.Link.Host != "front.example" || h.Link.Port != 443 {
			t.Fatal("incorrect public profile projection")
		}
		b, err := json.Marshal(h)
		if err != nil || bytes.Contains(b, []byte("fixture-private")) || (psk == "" && bytes.Contains(b, []byte("fixture-psk"))) {
			t.Fatal("unexpected key in snapshot")
		}
	}
	check("2022-blake3-aes-128-gcm", "fixture-psk")
	exec(`UPDATE profiles SET engine='singbox' WHERE id=$1`, profile)
	check("2022-blake3-aes-128-gcm", "fixture-psk")
	exec(`UPDATE profile_node_bindings SET overrides='{"method":"aes-128-gcm"}' WHERE id=$1`, binding)
	check("aes-128-gcm", "")
	exec(`UPDATE profile_node_bindings SET overrides='{"serverPsk":null}' WHERE id=$1`, binding)
	check("2022-blake3-aes-128-gcm", "")
	exec(`UPDATE profile_node_bindings SET overrides='{"serverPsk":{"extra":"fixture-private"}}' WHERE id=$1`, binding)
	check("", "")
	setPSK := func(value string) {
		exec(`UPDATE profile_node_bindings SET overrides=jsonb_build_object('serverPsk',$2::text) WHERE id=$1`, binding, value)
	}
	key := strings.Repeat("🧊", 64)
	setPSK(key)
	check("2022-blake3-aes-128-gcm", key)
	setPSK(key + "x")
	check("", "")
	key = strings.Repeat("雪", 128)
	setPSK(key)
	check("2022-blake3-aes-128-gcm", key)

	// An oversized override must not prevent an independent subscriber from losing a grant.
	const token = "synthetic-other-user"
	s := snapshot.Snapshot{
		Users: []contract.UserRecord{{ID: "other", TokenSHA256: fmt.Sprintf("%x", sha256.Sum256([]byte(token))),
			Status: "active", SquadIDs: []string{"other-squad"}, Credentials: contract.Credentials{XrayUUID: "other-uuid"}}},
		Squads: []contract.SquadRecord{{ID: "other-squad", HostGrant: &contract.SquadHostGrant{
			ProfileIDs: []string{"other-profile"}, HostIDs: []string{"other-host"}}}},
	}
	other := snapshot.DirectHost{ID: "other-host", ProfileID: "other-profile", Kind: "vless", Link: render.RealityLink{Host: "other.example", Port: 443, Name: "Other"}}
	m := mirror.New(kernel.SystemClock{})
	publish := func(revision string) string {
		t.Helper()
		hosts, err := snapshot.ReadDirectHosts(ctx, tx)
		if err != nil || len(hosts) != 1 {
			t.Fatal("could not read SS candidate")
		}
		s.DirectHosts = append(hosts, other)
		s.Format, s.BuiltAt = snapshot.FormatVersion, time.Now().UTC()
		wire, err := snapshot.Encode(s)
		if err != nil {
			t.Fatal(err)
		}
		next, err := snapshot.Decode(bytes.NewReader(wire))
		if err := m.Apply(revision, next, err); err != nil {
			t.Fatal(err)
		}
		body, err := m.DirectBody(token, "raw")
		if err != nil {
			t.Fatal(err)
		}
		return body
	}
	if !strings.HasPrefix(publish("before"), "vless://") {
		t.Fatal("independent subscriber missing before revocation")
	}
	exec(`UPDATE profile_node_bindings SET overrides=jsonb_build_object('serverPsk',repeat('x',1048577)) WHERE id=$1`, binding)
	check("", "")
	s.Users[0].SquadIDs = nil
	if publish("after") != "" {
		t.Fatal("independent revoked host still issued")
	}
	exec(`UPDATE profile_node_bindings SET overrides=overrides || '{"method":"aes-256-gcm"}' WHERE id=$1`, binding)
	check("aes-256-gcm", "")
}
