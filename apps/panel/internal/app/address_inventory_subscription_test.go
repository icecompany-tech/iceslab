package app

import (
	"bytes"
	"compress/gzip"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/mirror"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/snapshot"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/contract/addressinventory"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/schema"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/contract"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/users"
	wire "github.com/icecompany-tech/iceslab/packages/contract"
)

// TestAddressInventoryNotPublishedInSubscription checks the wire snapshot and
// rendered subscription for an independently usable, nonempty VLESS fixture.
func TestAddressInventoryNotPublishedInSubscription(t *testing.T) {
	dsn := os.Getenv("PANEL_SUB_RUNTIME_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("requires a fresh loopback iceslab_sub_runtime_test")
	}
	u, err := url.Parse(dsn)
	if err != nil || (u.Scheme != "postgres" && u.Scheme != "postgresql") || u.Hostname() != "127.0.0.1" ||
		u.Port() == "" || u.Path != "/iceslab_sub_runtime_test" || u.RawPath != "" || u.RawQuery != "sslmode=disable" || u.Fragment != "" {
		t.Fatal("requires loopback iceslab_sub_runtime_test with sslmode=disable")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
	defer cancel()
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal("open subscription fixture database")
	}
	defer pool.Close()
	var fresh bool
	if err := pool.QueryRow(ctx, "SELECT current_database()='iceslab_sub_runtime_test' AND inet_server_addr()='127.0.0.1'::inet AND to_regclass('public.users') IS NULL AND to_regnamespace('panel') IS NULL").Scan(&fresh); err != nil || !fresh {
		t.Fatal("requires a fresh subscription fixture database before migrations")
	}
	if err := schema.BootstrapStand(ctx, dsn, os.DirFS(filepath.Join("..", "..", "db", "migrations")), nil); err != nil {
		t.Fatalf("bootstrap subscription fixture: %v", err)
	}

	user, node, profile, binding, host, group := uuid.New(), uuid.New(), uuid.New(), uuid.New(), uuid.New(), uuid.New()
	token := uuid.NewString()
	const endpoint = "e4-subscription-fixture.invalid"
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, query, args...); err != nil {
			t.Fatalf("seed or update subscription fixture: %v", err)
		}
	}
	exec(`INSERT INTO users(id,short_id,username,subscription_token,hysteria_password,amneziawg_private_key,amneziawg_public_key,naive_password,xray_uuid,enabled_protocols,updated_at,hwid_device_limit)
		VALUES($1,$2,'e4-sub-fixture',$3,'test','test','test','test',$1,'["xray"]',now(),1)`, user, user.String()[:8], token)
	exec(`INSERT INTO nodes(id,name,address,status,heartbeat_secret,updated_at) VALUES($1,'e4-sub-node','127.0.0.1:9','online','fixture',now())`, node)
	exec(`INSERT INTO profiles(id,name,protocol,config) VALUES($1,'e4-sub-fixture','xray','{"subprotocol":"vless","security":"none"}')`, profile)
	exec(`INSERT INTO profile_node_bindings(id,node_id,profile_id,port,transport) VALUES($1,$2,$3,443,'tcp')`, binding, node, profile)
	exec(`INSERT INTO hosts(id,binding_id,remark,address_override,priority,updated_at,link_changed_at) VALUES($1,$2,'e4-sub-fixture',$3,1,now(),now())`, host, binding, endpoint)
	exec(`INSERT INTO groups(id,name,updated_at) VALUES($1,'e4-sub-fixture',now())`, group)
	exec(`INSERT INTO group_profiles(group_id,profile_id) VALUES($1,$2)`, group, profile)
	exec(`INSERT INTO group_hosts(group_id,host_id) VALUES($1,$2)`, group, host)
	exec(`INSERT INTO group_members(group_id,user_id) VALUES($1,$2)`, group, user)

	now := time.Now().UTC()
	clock := kernel.FixedClock(now)
	publisher := snapshot.NewPublisher(snapshotSource(pool), clock)
	m := mirror.New(clock)
	hwid := users.NewHWIDWriter(pool)
	handler := subscriptionHTTP{
		devices: newDevicePatterns(), held: m, queue: &publicRequestLog{}, clock: clock,
		check: func(ctx context.Context, p devicePayload) (contract.HWIDCheck, error) {
			return hwid.Authorize(ctx, p.UserID, p.TokenHash, p.HWID, p.Family, 5)
		},
	}
	const localIP, observedIP, expectedIP = "10.233.197.219", "8.26.56.26", "9.9.9.10"
	const iface, observerA, observerB = "e4-hidden-iface", "e4-hidden-observer-a", "e4-hidden-observer-b"
	addressID, generation := uuid.New(), uuid.New()
	hidden := []string{localIP, observedIP, expectedIP, iface, observerA, observerB, addressID.String(), generation.String()}
	assertHidden := func(label, output string) {
		t.Helper()
		for i, marker := range hidden {
			if strings.Contains(output, marker) {
				t.Fatalf("%s leaked inventory marker %d", label, i)
			}
		}
	}
	get := func(status int) (fingerprint, response string) {
		t.Helper()
		if _, err := publisher.Rebuild(ctx); err != nil {
			t.Fatalf("rebuild subscription snapshot: %v", err)
		}
		built := publisher.Current()
		if built == nil {
			t.Fatal("subscription snapshot was not built")
		}
		stream, err := gzip.NewReader(bytes.NewReader(built.Body))
		if err != nil {
			t.Fatal(err)
		}
		raw, err := io.ReadAll(io.LimitReader(stream, 1<<20))
		if closeErr := stream.Close(); err != nil || closeErr != nil {
			t.Fatalf("read snapshot wire: %v %v", err, closeErr)
		}
		assertHidden("published snapshot", string(raw))
		view, err := snapshot.DecodeTagged(bytes.NewReader(built.Body), built.Fingerprint)
		if err != nil {
			t.Fatalf("decode published snapshot: %v", err)
		}
		if err := m.Apply(built.Fingerprint, view, nil); err != nil {
			t.Fatalf("apply published snapshot: %v", err)
		}
		req := httptest.NewRequest(http.MethodGet, "/sub/"+token+"/raw", nil).WithContext(ctx)
		req.Header.Set("X-Hwid", "e4-fixture-device")
		reply := httptest.NewRecorder()
		handler.ServeHTTP(reply, req)
		response = reply.Body.String()
		assertHidden("subscription body", response)
		assertHidden("subscription headers", fmt.Sprint(reply.Header()))
		if reply.Code != status {
			t.Fatalf("subscription status=%d, want %d", reply.Code, status)
		}
		return built.Fingerprint, response
	}
	// Enroll the fixture HWID before comparing snapshot fingerprints.
	_, _ = get(http.StatusOK)
	before, link := get(http.StatusOK)
	parsed, err := url.Parse(strings.TrimSpace(link))
	if err != nil || parsed.Scheme != "vless" || parsed.Hostname() != endpoint || parsed.Port() != "443" ||
		parsed.User == nil || parsed.User.Username() != user.String() {
		t.Fatal("baseline lacks the granted VLESS endpoint")
	}

	store := addressinventory.New(pool)
	ticket, err := store.Begin(ctx, node)
	if err != nil || ticket <= 0 {
		t.Fatalf("reserve inventory poll: %v", err)
	}
	observation := wire.AddressSnapshot{
		Schema: 1, NodeID: node.String(), Generation: generation.String(), Revision: "1",
		ObservedAt: now.Format(time.RFC3339Nano), Routes: []wire.AddressRoute{},
		Addresses: []wire.AddressObservation{{
			ID: addressID.String(), Interface: iface, LocalIP: localIP, PrefixLength: 24, Up: true, Kind: "host",
			Observations: []wire.AddressProbe{
				{Observer: observerA, PublicIP: observedIP, Status: "ok"},
				{Observer: observerB, PublicIP: observedIP, Status: "ok"},
			},
		}},
	}
	if saved, err := store.Save(ctx, node, ticket, observation, now); err != nil || !saved {
		t.Fatalf("save address fixture: saved=%v err=%v", saved, err)
	}
	if visible, found, err := store.Read(ctx, node, now); err != nil || !found || len(visible.Addresses) != 1 ||
		visible.Addresses[0].PublicIP != observedIP || visible.Addresses[0].State != "confirmed" {
		t.Fatal("address fixture is absent from operator inventory")
	}
	if after, got := get(http.StatusOK); after != before || got != link {
		t.Fatal("inventory snapshot changed the published subscription")
	}
	if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		updated, err := addressinventory.ChangeExpectation(ctx, tx, addressinventory.ExpectationChange{
			Node: node, Address: addressID, Generation: generation, Revision: "1", Version: 0, IP: expectedIP,
		}, clock)
		if err == nil && (len(updated.Addresses) != 1 || updated.Addresses[0].ExpectedIP != expectedIP ||
			updated.Addresses[0].State != "conflict") {
			return fmt.Errorf("expected diagnostic conflict in the inventory")
		}
		return err
	}); err != nil {
		t.Fatalf("change expected address fixture: %v", err)
	}
	if after, got := get(http.StatusOK); after != before || got != link {
		t.Fatal("expected IP changed the published subscription")
	}

	exec(`UPDATE users SET sub_revoked_at=now(), updated_at=now() WHERE id=$1`, user)
	if after, refusal := get(http.StatusForbidden); after == before || !strings.Contains(refusal, "REVOKED") ||
		strings.Contains(refusal, endpoint) {
		t.Fatal("revocation did not close the subscription")
	}
}
