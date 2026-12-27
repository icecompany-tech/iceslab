package parity_test

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/contract/addressinventory"
	wire "github.com/icecompany-tech/iceslab/packages/contract"
)

// TestE4AddressInventoryOperatorRead covers the operator half of IP-01. It
// exercises scope, unknown-node and both empty and non-empty snapshot
// behaviour against the real API stand.
func TestE4AddressInventoryOperatorRead(t *testing.T) {
	withNativeOperator(t, func(f nativeOperator) {
		node, emptyNode := uuid.New(), uuid.New()
		for i, id := range []uuid.UUID{node, emptyNode} {
			address := []string{"192.0.2.44", "192.0.2.45"}[i]
			f.exec(`INSERT INTO nodes(id,name,address,status,heartbeat_secret,updated_at) VALUES($1,$2,$3,'online','fixture-address-node',now())`, id, "address-operator-"+id.String()[:8], address)
		}
		f.cleanup(func() { f.exec("DELETE FROM nodes WHERE id=ANY($1::uuid[])", []uuid.UUID{node, emptyNode}) })
		store := addressinventory.New(f.pool)
		ticket, err := store.Begin(f.ctx, node)
		if err != nil || ticket == 0 {
			t.Fatalf("begin address inventory: ticket=%d err=%v", ticket, err)
		}
		snapshot := wire.AddressSnapshot{
			Schema: 1, NodeID: node.String(), Generation: uuid.NewString(), Revision: "1",
			ObservedAt: time.Now().UTC().Format(time.RFC3339Nano), Routes: []wire.AddressRoute{},
			Addresses: []wire.AddressObservation{{
				ID: uuid.NewSHA1(node, []byte("eth0|10.0.0.2")).String(), Interface: "eth0", LocalIP: "10.0.0.2", PrefixLength: 24, Up: true, Kind: "host",
				Observations: []wire.AddressProbe{{Observer: "a", PublicIP: "1.1.1.1", Status: "ok"}, {Observer: "b", PublicIP: "1.1.1.1", Status: "ok"}},
			}, {ID: uuid.NewSHA1(node, []byte("eth1|10.0.1.2")).String(), Interface: "eth1", LocalIP: "10.0.1.2", PrefixLength: 24, Up: true, Kind: "host",
				Observations: []wire.AddressProbe{{Observer: "a", PublicIP: "8.8.8.8", Status: "ok"}, {Observer: "b", PublicIP: "8.8.8.8", Status: "ok"}},
			}},
		}
		if saved, err := store.Save(f.ctx, node, ticket, snapshot, time.Now().UTC()); err != nil || !saved {
			t.Fatalf("save address inventory: saved=%v err=%v", saved, err)
		}
		reader := f.token(`["nodes:read"]`, nil)
		other := f.token(`["sub:read"]`, nil)
		monitor := f.token(`["monitor:read"]`, nil)
		wildcard := f.token(`["*"]`, nil)
		restricted := f.token(`["nodes:read"]`, `["GET /api/nodes/:id"]`)
		path := "/api/nodes/" + node.String() + "/address-inventory"
		client := &http.Client{Timeout: 3 * time.Second}
		defer client.CloseIdleConnections()
		session := nativeReadSession(t, f, client)
		requestSession := func(method, path, origin string, payload []byte) (int, http.Header, []byte) {
			req, err := http.NewRequestWithContext(f.ctx, method, f.origin+path, strings.NewReader(string(payload)))
			if err != nil {
				t.Fatal(err)
			}
			req.AddCookie(session)
			if origin != "" {
				req.Header.Set("Origin", origin)
			}
			if len(payload) != 0 {
				req.Header.Set("Content-Type", "application/json")
			}
			resp, err := client.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = resp.Body.Close() }()
			body, err := io.ReadAll(resp.Body)
			if err != nil {
				t.Fatal(err)
			}
			return resp.StatusCode, resp.Header.Clone(), body
		}
		readSession := func(path string, want int) (http.Header, map[string]any) {
			status, headers, body := requestSession(http.MethodGet, path, "", nil)
			if status != want {
				t.Fatalf("HTTP %d, want %d: %s", status, want, body)
			}
			var out map[string]any
			if err := json.Unmarshal(body, &out); err != nil {
				t.Fatal(err)
			}
			return headers, out
		}
		callSession := func(path string, want int) map[string]any {
			_, out := readSession(path, want)
			return out
		}
		requestToken := func(method, path, token string, payload []byte) (int, []byte) {
			status, body := f.call(method, path, token, string(payload))
			encoded, err := json.Marshal(body)
			if err != nil {
				t.Fatal(err)
			}
			return status, encoded
		}

		var inventoryHeaders http.Header
		var inventoryBody map[string]any
		t.Run("authorized ready snapshot is diagnostic", func(t *testing.T) {
			inventoryHeaders, inventoryBody = readSession(path, http.StatusOK)
			body := inventoryBody
			addresses, ok := body["addresses"].([]any)
			if body["nodeId"] != node.String() || body["status"] != "ready" || !ok || len(addresses) != 2 {
				t.Fatalf("body=%v, want ready with two addresses", body)
			}
			row, ok := addresses[0].(map[string]any)
			if !ok || row["publicIp"] != "1.1.1.1" || row["state"] != "confirmed" {
				t.Fatalf("operator projection=%v, want confirmed public IP", addresses[0])
			}
			row, ok = addresses[1].(map[string]any)
			if !ok || row["publicIp"] != "8.8.8.8" || row["state"] != "confirmed" {
				t.Fatalf("second operator projection=%v, want confirmed public IP", addresses[1])
			}
			for key := range body {
				if key == "routes" || key == "publicProbeURL" {
					t.Fatalf("operator response leaked internal field %q", key)
				}
			}
			if _, ok := row["observations"]; ok {
				t.Fatal("operator response leaked observer details")
			}
		})
		addresses := inventoryBody["addresses"].([]any)
		addressRow := addresses[0].(map[string]any)
		addressID := addressRow["id"].(string)
		generation := inventoryHeaders.Get("X-Iceslab-Inventory-Generation")
		revision := inventoryHeaders.Get("X-Iceslab-Inventory-Revision")
		version := inventoryHeaders.Get("X-Iceslab-Expectation-Version")
		expectationPath := path + "/" + addressID + "/expectation"
		payload := func(gen, rev, ver, expected string) []byte {
			raw, err := json.Marshal(map[string]string{"generation": gen, "revision": rev, "expectationVersion": ver, "expectedIp": expected})
			if err != nil {
				t.Fatal(err)
			}
			return raw
		}
		putExpectation := func(origin, gen, rev, ver, expected string) (int, http.Header, map[string]any) {
			status, headers, raw := requestSession(http.MethodPut, expectationPath, origin, payload(gen, rev, ver, expected))
			var body map[string]any
			if len(raw) != 0 {
				if err := json.Unmarshal(raw, &body); err != nil {
					t.Fatal(err)
				}
			}
			return status, headers, body
		}
		t.Run("filled read publishes versions", func(t *testing.T) {
			if generation == "" || revision == "" || version != "0" {
				t.Fatalf("inventory headers generation=%q revision=%q expectationVersion=%q", generation, revision, version)
			}
		})
		t.Run("token and foreign origin are forbidden", func(t *testing.T) {
			raw := payload(generation, revision, version, "9.9.9.9")
			if status, _ := requestToken(http.MethodPut, expectationPath, reader, raw); status != http.StatusForbidden {
				t.Fatalf("token PUT status=%d, want 403", status)
			}
			status, _, _ := requestSession(http.MethodPut, expectationPath, "https://foreign.example", raw)
			if status != http.StatusForbidden {
				t.Fatalf("foreign Origin PUT status=%d, want 403", status)
			}
		})
		t.Run("admin change produces conflict then explicit clear", func(t *testing.T) {
			status, headers, body := putExpectation(f.origin, generation, revision, version, "9.9.9.9")
			if status != http.StatusOK || headers.Get("X-Iceslab-Expectation-Version") != "1" {
				t.Fatalf("set status=%d expectationVersion=%q body=%v", status, headers.Get("X-Iceslab-Expectation-Version"), body)
			}
			rows, _ := body["addresses"].([]any)
			row, _ := rows[0].(map[string]any)
			if row["expectedIp"] != "9.9.9.9" || row["state"] != "conflict" {
				t.Fatalf("set projection=%v, want conflict", row)
			}
			if status, _, body := putExpectation(f.origin, generation, revision, version, "8.8.8.8"); status != http.StatusConflict || body["error"] != "ADDRESS_INVENTORY_CHANGED" {
				t.Fatalf("stale duplicate status=%d body=%v, want 409 ADDRESS_INVENTORY_CHANGED", status, body)
			}
			status, headers, body = putExpectation(f.origin, generation, revision, "1", "")
			if status != http.StatusOK || headers.Get("X-Iceslab-Expectation-Version") != "2" {
				t.Fatalf("clear status=%d expectationVersion=%q body=%v", status, headers.Get("X-Iceslab-Expectation-Version"), body)
			}
			rows, _ = body["addresses"].([]any)
			row, _ = rows[0].(map[string]any)
			if row["expectedIp"] != "" || row["state"] != "confirmed" {
				t.Fatalf("clear projection=%v, want confirmed without expectation", row)
			}
		})
		t.Run("old revision and missing address refuse", func(t *testing.T) {
			if status, _, body := putExpectation(f.origin, generation, "2", "2", "9.9.9.9"); status != http.StatusConflict || body["error"] != "ADDRESS_INVENTORY_CHANGED" {
				t.Fatalf("old revision status=%d body=%v, want 409 ADDRESS_INVENTORY_CHANGED", status, body)
			}
			missing := path + "/" + uuid.NewString() + "/expectation"
			status, _, raw := requestSession(http.MethodPut, missing, f.origin, payload(generation, revision, "2", "9.9.9.9"))
			if status != http.StatusNotFound {
				t.Fatalf("missing address status=%d body=%s, want 404", status, raw)
			}
		})
		t.Run("authorized empty snapshot is explicit", func(t *testing.T) {
			body := callSession("/api/nodes/"+emptyNode.String()+"/address-inventory", http.StatusOK)
			addresses, ok := body["addresses"].([]any)
			if body["nodeId"] != emptyNode.String() || body["status"] != "unknown" || !ok || addresses == nil || len(addresses) != 0 {
				t.Fatalf("body=%v, want unknown with empty addresses", body)
			}
		})
		t.Run("scope is enforced without probing", func(t *testing.T) {
			for name, token := range map[string]string{"nodes scope": reader, "wrong scope": other, "monitor scope": monitor, "wildcard scope": wildcard, "restricted operation": restricted} {
				if status, _ := f.call(http.MethodGet, path, token, ""); status != http.StatusForbidden {
					t.Fatalf("%s status=%d, want 403", name, status)
				}
				if status, _ := f.call(http.MethodGet, "/api/nodes/not-a-uuid/address-inventory", token, ""); status != http.StatusForbidden {
					t.Fatalf("%s malformed-id status=%d, want forbidden before validation", name, status)
				}
			}
			if status, _ := f.call(http.MethodGet, path, "", ""); status != http.StatusUnauthorized {
				t.Fatalf("anonymous status=%d, want 401", status)
			}
			if status, _ := f.call(http.MethodGet, "/api/nodes/not-a-uuid/address-inventory", "", ""); status != http.StatusUnauthorized {
				t.Fatalf("anonymous malformed-id status=%d, want 401 before validation", status)
			}
		})
		t.Run("unknown node is not an empty successful snapshot", func(t *testing.T) {
			callSession("/api/nodes/"+uuid.NewString()+"/address-inventory", http.StatusNotFound)
		})
	})
}
