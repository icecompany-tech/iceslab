package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/danielgtaylor/huma/v2/adapters/humago"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	fleet "github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/contract"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/contract/addressinventory"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/schema"
	wire "github.com/icecompany-tech/iceslab/packages/contract"
)

func TestAddressInventoryOperatorAccess(t *testing.T) {
	const path = "/api/nodes/not-a-uuid/address-inventory"
	handler := ShadowRoutes(nil, nil, kernel.SystemClock{}, nil, "test", shadowVerifier{})
	reply := httptest.NewRecorder()
	handler.ServeHTTP(reply, httptest.NewRequest(http.MethodGet, path, nil))
	if reply.Code != http.StatusUnauthorized {
		t.Fatalf("anonymous status = %d", reply.Code)
	}
	for _, tc := range []struct {
		name, path string
		grant      *kernel.TokenGrant
		status     int
	}{
		{"monitor", path, &kernel.TokenGrant{Scopes: []string{"monitor:read"}}, http.StatusForbidden},
		{"other scope", path, &kernel.TokenGrant{Scopes: []string{"sub:read"}}, http.StatusForbidden},
		{"unselected operation", path, &kernel.TokenGrant{Scopes: []string{"nodes:read"}, Operations: []string{"GET /api/nodes/:id"}}, http.StatusForbidden},
		{"nodes read", path, &kernel.TokenGrant{Scopes: []string{"nodes:read"}}, http.StatusForbidden},
		{"wildcard", path, &kernel.TokenGrant{Scopes: []string{"*"}}, http.StatusForbidden},
		{"legacy unscoped", path, &kernel.TokenGrant{}, http.StatusForbidden},
		{"valid node token cannot reach storage", "/api/nodes/00000000-0000-0000-0000-000000000001/address-inventory", &kernel.TokenGrant{Scopes: []string{"nodes:read"}}, http.StatusForbidden},
		{"session reaches validation", path, nil, http.StatusBadRequest},
	} {
		t.Run(tc.name, func(t *testing.T) {
			handler := ShadowRoutes(nil, nil, kernel.SystemClock{}, nil, "test", shadowVerifier{grant: tc.grant})
			req := httptest.NewRequest(http.MethodGet, tc.path, nil)
			req.Header.Set("Authorization", "Bearer fixture")
			reply := httptest.NewRecorder()
			handler.ServeHTTP(reply, req)
			if reply.Code != tc.status {
				t.Fatalf("status = %d, want %d", reply.Code, tc.status)
			}
			if tc.grant != nil && body(t, reply)["error"] != "OPERATOR_SESSION_REQUIRED" {
				t.Fatal("expected a session refusal before validation or storage access")
			}
		})
	}
}

type addressTestClock func() time.Time

func (clock addressTestClock) Now() time.Time { return clock() }

type addressAgentFunc func(context.Context, uuid.UUID) (wire.AddressSnapshot, error)

func (f addressAgentFunc) ReadAddressInventory(ctx context.Context, id uuid.UUID) (wire.AddressSnapshot, error) {
	return f(ctx, id)
}

func TestAddressInventoryLifecyclePostgres(t *testing.T) {
	dsn := os.Getenv("ICESLAB_FLEET_INVENTORY_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("requires an isolated iceslab_fleet_inventory_test database")
	}
	u, err := url.Parse(dsn)
	if err != nil || (u.Scheme != "postgres" && u.Scheme != "postgresql") || u.Hostname() != "127.0.0.1" ||
		u.Port() == "" || u.Path != "/iceslab_fleet_inventory_test" || u.RawQuery != "" || u.Fragment != "" {
		t.Fatal("requires a dedicated loopback database")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 40*time.Second)
	defer cancel()
	if err := schema.MigratePublic(ctx, dsn, os.DirFS(filepath.Join("..", "..", "db", "migrations"))); err != nil {
		t.Fatal(err)
	}
	if err := schema.Up(ctx, dsn); err != nil {
		t.Fatal(err)
	}
	db, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)
	var empty bool
	if err := db.QueryRow(ctx, "SELECT NOT EXISTS (SELECT FROM nodes)").Scan(&empty); err != nil || !empty {
		t.Fatal("requires a fresh inventory fixture database")
	}
	first, second := uuid.New(), uuid.New()
	for i, node := range []uuid.UUID{first, second} {
		if _, err := db.Exec(ctx, "INSERT INTO nodes (id,name,address,status,heartbeat_secret,updated_at) VALUES ($1,$2,$3,'online','synthetic',now())", node, node.String(), fmt.Sprintf("192.0.2.%d", i+9)); err != nil {
			t.Fatal(err)
		}
	}
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	store := addressinventory.New(db)
	next := func(node uuid.UUID) int64 {
		t.Helper()
		ticket, err := store.Begin(ctx, node)
		if err != nil || ticket == 0 {
			t.Fatalf("begin: %d %v", ticket, err)
		}
		return ticket
	}
	save := func(node uuid.UUID, ticket int64, snap wire.AddressSnapshot, want bool) {
		t.Helper()
		got, err := store.Save(ctx, node, ticket, snap, now)
		if err != nil || got != want {
			t.Fatalf("save accepted = %v, want %v: %v", got, want, err)
		}
	}
	read := func(node uuid.UUID) addressinventory.Inventory {
		t.Helper()
		got, found, err := store.Read(ctx, node, now)
		if err != nil || !found {
			t.Fatalf("read found = %v: %v", found, err)
		}
		return got
	}
	checkIPs := func(want ...string) {
		t.Helper()
		got, err := store.ConfirmedPublicIPs(ctx, now)
		if err != nil || !slices.Equal(got, want) {
			t.Fatalf("aggregated IPs = %v, want %v: %v", got, want, err)
		}
	}
	snapshot := func(node uuid.UUID, generation, localIP, publicIP string) wire.AddressSnapshot {
		return wire.AddressSnapshot{Schema: 1, NodeID: node.String(), Generation: generation,
			Revision: "1", ObservedAt: now.Format(time.RFC3339Nano), Routes: []wire.AddressRoute{},
			Addresses: []wire.AddressObservation{{ID: uuid.NewSHA1(node, []byte(localIP)).String(), Interface: "eth0",
				LocalIP: localIP, PrefixLength: 24, Up: true, Kind: "host",
				Observations: []wire.AddressProbe{{Observer: "one", PublicIP: publicIP, Status: "ok"},
					{Observer: "two", PublicIP: publicIP, Status: "ok"}}}},
		}
	}
	a := snapshot(first, uuid.NewString(), "10.0.0.1", "8.8.4.4")
	a.Addresses = append(a.Addresses, wire.AddressObservation{
		ID: uuid.NewString(), Interface: "docker0", LocalIP: "172.18.0.1", PrefixLength: 16, Up: true, Kind: "container",
		Observations: []wire.AddressProbe{},
	})
	b := snapshot(second, uuid.NewString(), "10.0.0.2", "8.8.4.4")
	old := next(first)
	newer := next(first)
	save(first, old, a, false)
	save(first, newer, a, true)
	save(second, next(second), b, true)
	checkIPs("8.8.4.4")
	testAddressExpectation(t, db, now, first, a, b)
	handler := ShadowRoutes(db, nil, kernel.FixedClock(now), nil, "test", shadowVerifier{})
	readHTTP := func(id uuid.UUID) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, "/api/nodes/"+id.String()+"/address-inventory", nil)
		req.Header.Set("Authorization", "Bearer fixture")
		reply := httptest.NewRecorder()
		handler.ServeHTTP(reply, req)
		return reply
	}
	reply := readHTTP(first)
	if reply.Code != http.StatusOK || reply.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("session inventory: status=%d cache-control=%q", reply.Code, reply.Header().Get("Cache-Control"))
	}
	inventory := body(t, reply)
	addresses, ok := inventory["addresses"].([]any)
	if inventory["status"] != "ready" || inventory["nodeId"] != first.String() || !ok || len(addresses) != 2 {
		t.Fatal("session did not receive the stored inventory")
	}
	if entry, ok := addresses[0].(map[string]any); !ok || entry["localIp"] != "10.0.0.1" || entry["state"] != "confirmed" {
		t.Fatal("session received the wrong address")
	}
	if reply := readHTTP(uuid.New()); reply.Code != http.StatusNotFound || body(t, reply)["error"] != "NOT_FOUND" {
		t.Fatal("unknown node did not get a domain 404")
	}
	now = now.Add(time.Second)
	replay := a
	replay.ObservedAt = now.Format(time.RFC3339Nano)
	save(first, next(first), replay, false)
	if got := read(first); got.ObservedAt != a.ObservedAt || got.Addresses[0].State != "confirmed" {
		t.Fatalf("replay changed evidence: %+v", got)
	}

	changed := snapshot(first, uuid.NewString(), "10.0.0.1", "9.9.9.9")
	save(first, next(first), changed, true)
	if got := read(first); got.Addresses[0].ID != a.Addresses[0].ID || got.Addresses[0].State != "conflict" ||
		got.Addresses[0].ExpectedIP != "" || got.Addresses[0].Reason != "observed_ip_changed" {
		t.Fatalf("floating IP change did not preserve the address ID and block confirmation: %+v", got)
	}
	checkIPs("8.8.4.4")

	now = now.Add(time.Second)
	store = addressinventory.New(db)
	replay.Revision = "9223372036854775809"
	replay.ObservedAt = now.Format(time.RFC3339Nano)
	save(first, next(first), replay, false)
	changed.Revision = "9223372036854775809"
	changed.ObservedAt = now.Format(time.RFC3339Nano)
	changed.Addresses = []wire.AddressObservation{}
	save(first, next(first), changed, true)
	if got := read(first); got.Status != "ready" || got.Addresses == nil || len(got.Addresses) != 0 {
		t.Fatalf("empty replacement was not applied: %+v", got)
	}
	worker := addressInventoryWorker{store: store, clock: kernel.FixedClock(now), agent: addressAgentFunc(func(_ context.Context, node uuid.UUID) (wire.AddressSnapshot, error) {
		if node == first {
			return wire.AddressSnapshot{}, fleet.ErrAgentUnsupported
		}
		return wire.AddressSnapshot{}, errors.New("synthetic network failure")
	})}
	if err := worker.Work(ctx, nil); err != nil {
		t.Fatal(err)
	}
	if read(first).Status != "unsupported" || read(second).Status != "stale" {
		t.Fatal("explicit unsupported and failed polls must have distinct statuses")
	}
	checkIPs()
	lateFailure := next(second)
	save(second, next(second), b, true)
	if err := store.MarkFailed(ctx, second, lateFailure, true); err != nil {
		t.Fatal(err)
	}
	if got := read(second); got.Status != "ready" || got.ObservedAt != b.ObservedAt {
		t.Fatal("retry changed observation time or a late failure invalidated current evidence")
	}
	checkIPs("8.8.4.4")
	now = now.Add(addressinventory.MaxAge)
	b.ObservedAt = now.Format(time.RFC3339Nano)
	save(second, next(second), b, false)
	if got := read(second); got.Status != "stale" || got.Addresses[0].State != "unverified" {
		t.Fatalf("same revision refreshed stale evidence: %+v", got)
	}
	checkIPs()
	var state string
	if err := db.QueryRow(ctx, "SELECT status FROM nodes WHERE id=$1", second).Scan(&state); err != nil || state != "online" {
		t.Fatalf("inventory collection affected node health: %s %v", state, err)
	}
}

func testAddressExpectation(t *testing.T, db *pgxpool.Pool, now time.Time, node uuid.UUID, snapshot, otherSnapshot wire.AddressSnapshot) {
	t.Helper()
	const origin = "https://fixture.example"
	p := kernel.Principal{AdminID: uuid.NewString(), AdminLabel: "synthetic", Role: "admin"}
	if _, err := db.Exec(t.Context(), "INSERT INTO admin_users (id,username,password_hash,updated_at) VALUES ($1,$2,'synthetic',now())", p.AdminID, p.AdminLabel); err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	api := humago.New(mux, apiConfig("test"))
	registerAddressExpectation(api, Parts{Auth: releaseAccessVerifier{p: p}}, db, origin, kernel.FixedClock(now))
	path := "/api/nodes/" + node.String() + "/address-inventory/"
	address := snapshot.Addresses[0].ID
	runRaw := func(addr, requestOrigin, content, raw string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPut, path+addr+"/expectation", strings.NewReader(raw))
		req.Header.Set("Content-Type", content)
		req.Header.Set("Origin", requestOrigin)
		req.AddCookie(&http.Cookie{Name: "iceslab_auth", Value: "fixture"})
		reply := httptest.NewRecorder()
		mux.ServeHTTP(reply, req)
		return reply
	}
	run := func(addr, requestOrigin, content string, payload map[string]string) *httptest.ResponseRecorder {
		raw, err := json.Marshal(payload)
		if err != nil {
			return httptest.NewRecorder()
		}
		return runRaw(addr, requestOrigin, content, string(raw))
	}
	payload := func(version, expected string) map[string]string {
		return map[string]string{"generation": snapshot.Generation, "revision": snapshot.Revision, "expectationVersion": version, "expectedIp": expected}
	}
	for _, c := range []struct {
		name, addr, origin, content string
		status                      int
		edit                        func(map[string]string)
	}{
		{"foreign origin", address, "https://other.example", "application/json", 403, nil},
		{"empty origin", address, "", "application/json", 403, nil},
		{"form content", address, origin, "text/plain", 415, nil},
		{"foreign source", otherSnapshot.Addresses[0].ID, origin, "application/json", 404, nil},
		{"excluded source", snapshot.Addresses[1].ID, origin, "application/json", 404, nil},
		{"old generation", address, origin, "application/json", 409, func(p map[string]string) { p["generation"] = uuid.NewString() }},
		{"zero generation", address, origin, "application/json", 400, func(p map[string]string) { p["generation"] = uuid.Nil.String() }},
		{"stale revision", address, origin, "application/json", 409, func(p map[string]string) { p["revision"] = "2" }},
		{"missing version", address, origin, "application/json", 400, func(p map[string]string) { delete(p, "expectationVersion") }},
		{"missing expected IP", address, origin, "application/json", 400, func(p map[string]string) { delete(p, "expectedIp") }},
		{"private", address, origin, "application/json", 400, func(p map[string]string) { p["expectedIp"] = "10.0.0.2" }},
		{"documentation prefix", address, origin, "application/json", 400, func(p map[string]string) { p["expectedIp"] = "192.0.2.9" }},
		{"noncanonical IPv6", address, origin, "application/json", 400, func(p map[string]string) { p["expectedIp"] = "2606:4700:0000::1111" }},
	} {
		t.Run(c.name, func(t *testing.T) {
			input := payload("0", "9.9.9.9")
			if c.edit != nil {
				c.edit(input)
			}
			if reply := run(c.addr, c.origin, c.content, input); reply.Code != c.status {
				t.Fatalf("write status=%d, want %d: %s", reply.Code, c.status, reply.Body.String())
			}
		})
	}

	base := fmt.Sprintf(`{"generation":%q,"revision":"1","expectationVersion":"0","expectedIp":"9.9.9.9"`, snapshot.Generation)
	for _, rejected := range []struct {
		name, raw string
		status    int
	}{
		{"repeated expected IP", base + `,"expectedIp":""}`, 400},
		{"escaped repeated expected IP", base + `,"expected\u0049p":""}`, 400},
		{"repeated version", base + `,"expectationVersion":"1"}`, 400},
		{"case alias", strings.Replace(base, `"expectedIp"`, `"ExpectedIP"`, 1) + "}", 400},
		{"null", strings.Replace(base, `"9.9.9.9"`, "null", 1) + "}", 400},
		{"number version", strings.Replace(base, `"0"`, "0", 1) + "}", 400},
		{"trailing object", base + "}{}", 400},
		{"unknown field", base + `,"extra":""}`, 400},
		{"oversized", base + "}" + strings.Repeat(" ", 4096), 413},
	} {
		t.Run(rejected.name, func(t *testing.T) {
			if reply := runRaw(address, origin, "application/json", rejected.raw); reply.Code != rejected.status {
				t.Fatalf("malformed payload status=%d, want %d", reply.Code, rejected.status)
			}
		})
	}
	for _, status := range []string{"offline", "online"} {
		if _, err := db.Exec(t.Context(), "UPDATE nodes SET status=$2 WHERE id=$1", node, status); err != nil {
			t.Fatal(err)
		}
		if status == "offline" {
			inventory, found, err := addressinventory.New(db).Read(t.Context(), node, now)
			if err != nil || !found || inventory.Status != "stale" || len(inventory.Addresses) != 2 ||
				inventory.Addresses[0].State != "unverified" || inventory.ExpectationVersion != "" {
				t.Fatal("offline node exposed confirmed or editable inventory")
			}
			if reply := run(address, origin, "application/json", payload("0", "9.9.9.9")); reply.Code != http.StatusConflict {
				t.Fatalf("offline expectation status=%d", reply.Code)
			}
		}
	}
	before, exists, err := addressinventory.New(db).Read(t.Context(), node, now)
	var auditCount int
	auditErr := db.QueryRow(t.Context(), "SELECT count(*) FROM admin_audit_events WHERE target_id=$1", node).Scan(&auditCount)
	if err != nil || auditErr != nil || !exists || before.ExpectationVersion != "0" || len(before.Addresses) != 2 ||
		before.Addresses[0].ExpectedIP != "" || auditCount != 0 {
		t.Fatalf("invalid bodies changed the expectation or audit count: version=%q count=%d err=%v %v", before.ExpectationVersion, auditCount, err, auditErr)
	}

	change := addressinventory.ExpectationChange{
		Node: node, Address: uuid.MustParse(address), Generation: uuid.MustParse(snapshot.Generation),
		Revision: snapshot.Revision, Version: 0, IP: "10.0.0.1",
	}
	if _, err := addressinventory.ChangeExpectation(t.Context(), nil, change, kernel.FixedClock(now)); !errors.Is(err, addressinventory.ErrInvalidExpectationIP) {
		t.Fatalf("invalid IP reached storage: %v", err)
	}
	txExpiry, err := db.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	change.IP = "9.9.9.9"
	clockCalls := 0
	clock := addressTestClock(func() time.Time {
		clockCalls++
		if clockCalls == 1 {
			return now
		}
		return now.Add(addressinventory.MaxAge)
	})
	_, err = addressinventory.ChangeExpectation(t.Context(), txExpiry, change, clock)
	if !errors.Is(err, addressinventory.ErrInventoryChanged) || clockCalls != 2 {
		_ = txExpiry.Rollback(t.Context())
		t.Fatalf("inventory accepted after lock wait: calls=%d err=%v", clockCalls, err)
	}
	if err := txExpiry.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}

	var wg sync.WaitGroup
	results := make(chan *httptest.ResponseRecorder, 2)
	for range 2 {
		wg.Go(func() { results <- run(address, origin, "application/json", payload("0", "9.9.9.9")) })
	}
	wg.Wait()
	close(results)
	var statuses []int
	for reply := range results {
		statuses = append(statuses, reply.Code)
		if reply.Code == http.StatusOK {
			entries, ok := body(t, reply)["addresses"].([]any)
			if !ok || len(entries) != 2 || reply.Header().Get("X-Iceslab-Expectation-Version") != "1" {
				t.Fatalf("missing update readback, version=%s", reply.Header().Get("X-Iceslab-Expectation-Version"))
			}
			if entry, ok := entries[0].(map[string]any); !ok || entry["expectedIp"] != "9.9.9.9" ||
				entry["state"] != "conflict" || entry["reason"] != "expected_ip_mismatch" {
				t.Fatal("manual mismatch did not block confirmation")
			}
		}
	}
	slices.Sort(statuses)
	if !slices.Equal(statuses, []int{200, 409}) {
		t.Fatalf("concurrent edit results = %v", statuses)
	}
	if clear := run(address, origin, "application/json", payload("1", "")); clear.Code != 200 ||
		clear.Header().Get("X-Iceslab-Expectation-Version") != "2" {
		t.Fatalf("explicit clear status=%d version=%s", clear.Code, clear.Header().Get("X-Iceslab-Expectation-Version"))
	}
	ctx := t.Context()
	var actions []string
	if err := db.QueryRow(ctx, `SELECT array_agg(action ORDER BY id) FROM admin_audit_events
		WHERE target_id=$1 AND source_network IS NULL AND target_label=$2
		  AND ((action='node.addressExpectation.set' AND detail=$3::jsonb)
		    OR (action='node.addressExpectation.clear' AND detail=$4::jsonb))`, node, "address "+address, `{"versionBefore":"0","versionAfter":"1"}`, `{"versionBefore":"1","versionAfter":"2"}`).Scan(&actions); err != nil ||
		!slices.Equal(actions, []string{"node.addressExpectation.set", "node.addressExpectation.clear"}) {
		t.Fatalf("journal events = %v: %v", actions, err)
	}
	if _, err := db.Exec(ctx, "ALTER TABLE admin_audit_events ADD CONSTRAINT fixture_reject_expectation CHECK (action <> 'node.addressExpectation.set') NOT VALID"); err != nil {
		t.Fatal(err)
	}
	if rejected := run(address, origin, "application/json", payload("2", "9.9.9.9")); rejected.Code != http.StatusInternalServerError {
		t.Fatalf("audit rejection status=%d", rejected.Code)
	}
	inventory, exists, err := addressinventory.New(db).Read(ctx, node, now)
	if err != nil || !exists || inventory.ExpectationVersion != "2" || inventory.Addresses[0].ExpectedIP != "" {
		t.Fatalf("audit failure left a mutation: found=%v err=%v", exists, err)
	}
	store := addressinventory.New(db)
	ticket, err := store.Begin(ctx, node)
	if err != nil || ticket <= 0 {
		t.Fatalf("reserve failed poll: %v", err)
	}
	tx, err := db.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	lockedStore := addressinventory.New(tx)
	if err := lockedStore.MarkFailed(ctx, node, ticket, true); err != nil {
		_ = tx.Rollback(ctx)
		t.Fatal(err)
	}
	touched, err := lockedStore.Save(ctx, node, ticket, snapshot, now)
	if err != nil || touched {
		_ = tx.Rollback(ctx)
		t.Fatalf("503 was cleared by a replay: restored=%v err=%v", touched, err)
	}
	_, err = addressinventory.ChangeExpectation(ctx, tx, addressinventory.ExpectationChange{
		Node: node, Address: uuid.MustParse(address), Generation: uuid.MustParse(snapshot.Generation),
		Revision: snapshot.Revision, Version: 2,
	}, kernel.FixedClock(now))
	if rollbackErr := tx.Rollback(ctx); rollbackErr != nil || !errors.Is(err, addressinventory.ErrInventoryChanged) {
		t.Fatalf("503 did not fence mutation: mutation=%v rollback=%v", err, rollbackErr)
	}
	ips, err := store.ConfirmedPublicIPs(ctx, now)
	if err != nil || !slices.Equal(ips, []string{"8.8.4.4"}) {
		t.Fatalf("clear did not restore diagnostic evidence: %v", err)
	}
}
