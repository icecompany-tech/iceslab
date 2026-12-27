package parity_test

import (
	"net/http"
	"testing"

	"github.com/google/uuid"

	panelapp "github.com/icecompany-tech/iceslab/apps/panel/internal/app"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/awgdevices"
)

type awgGrantSnapshot struct {
	Version int64
	Status  string
}

func awgGrantPath(device uuid.UUID) string {
	return "/api/product-access/awg-devices/" + device.String() + "/exit"
}

func readAWGGrantSnapshot(t *testing.T, body map[string]any) awgGrantSnapshot {
	t.Helper()
	if len(body) != 2 {
		t.Fatalf("AWG grant response leaked fields: %d", len(body))
	}
	if _, ok := body["version"]; !ok {
		t.Fatal("AWG grant response has no version")
	}
	if _, ok := body["status"]; !ok {
		t.Fatal("AWG grant response has no status")
	}
	return awgGrantSnapshot{Version: mapInt64(body, "version"), Status: mapString(body, "status")}
}

func awgGrantPayload(route panelapp.AWGPeerRoute, expectedVersion int64) map[string]any {
	return map[string]any{
		"action":           "assign",
		"expectedVersion":  expectedVersion,
		"deviceRevision":   route.Peer.DeviceRevision,
		"deliveryRevision": route.Peer.DeliveryRevision,
		"bindingId":        route.Peer.BindingID,
		"leaseId":          route.LeaseID,
		"leaseVersion":     route.LeaseVersion,
	}
}

func awgGrantRead(t *testing.T, f productAccessOperator, device awgdevices.Device, want int64, state string) {
	t.Helper()
	status, body := f.request(t, true, http.MethodGet, awgGrantPath(device.DeviceID), nil, f.origin)
	if status != http.StatusOK {
		t.Fatalf("AWG grant GET status %d", status)
	}
	got := readAWGGrantSnapshot(t, body)
	if got.Version != want || got.Status != state {
		t.Fatalf("AWG grant GET version/status %d/%s want %d/%s", got.Version, got.Status, want, state)
	}
}

func awgGrantAssign(t *testing.T, f productAccessOperator, device awgdevices.Device, route panelapp.AWGPeerRoute, expectedVersion int64) int64 {
	t.Helper()
	status, body := f.request(t, true, http.MethodPut, awgGrantPath(device.DeviceID), awgGrantPayload(route, expectedVersion), f.origin)
	if status != http.StatusOK {
		t.Fatalf("AWG grant assign status %d", status)
	}
	got := readAWGGrantSnapshot(t, body)
	if got.Status != "assigned" || got.Version != expectedVersion+1 {
		t.Fatalf("AWG grant assign version/status %d/%s want %d/assigned", got.Version, got.Status, expectedVersion+1)
	}
	return got.Version
}

func awgGrantRevoke(t *testing.T, f productAccessOperator, device awgdevices.Device, expectedVersion int64) int64 {
	t.Helper()
	status, body := f.request(t, true, http.MethodPut, awgGrantPath(device.DeviceID), map[string]any{
		"action": "revoke", "expectedVersion": expectedVersion,
	}, f.origin)
	if status != http.StatusOK {
		t.Fatalf("AWG grant revoke status %d", status)
	}
	got := readAWGGrantSnapshot(t, body)
	if got.Status != "revoked" || got.Version != expectedVersion+1 {
		t.Fatalf("AWG grant revoke version/status %d/%s want %d/revoked", got.Version, got.Status, expectedVersion+1)
	}
	return got.Version
}

func expectAWGGrantStatus(t *testing.T, f productAccessOperator, session bool, method, path string, body any, origin string, want int) {
	t.Helper()
	status, _ := f.request(t, session, method, path, body, origin)
	if status != want {
		t.Fatalf("AWG grant %s %s status %d want %d", method, path, status, want)
	}
}

func checkAWGGrantNegatives(t *testing.T, f productAccessOperator, device awgdevices.Device, route panelapp.AWGPeerRoute) {
	t.Helper()
	path := awgGrantPath(device.DeviceID)
	expectAWGGrantStatus(t, f, false, http.MethodGet, path, nil, f.origin, http.StatusUnauthorized)
	expectAWGGrantStatus(t, f, true, http.MethodPut, path, awgGrantPayload(route, 0), "https://foreign.example.test", http.StatusForbidden)
	expectAWGGrantStatus(t, f, true, http.MethodPut, path, map[string]any{"action": "unknown", "expectedVersion": 0}, f.origin, http.StatusBadRequest)
	foreignBinding := route
	foreignBinding.Peer.BindingID = uuid.New()
	expectAWGGrantStatus(t, f, true, http.MethodPut, path, awgGrantPayload(foreignBinding, 0), f.origin, http.StatusConflict)
	staleDelivery := route
	staleDelivery.Peer.DeliveryRevision++
	expectAWGGrantStatus(t, f, true, http.MethodPut, path, awgGrantPayload(staleDelivery, 0), f.origin, http.StatusConflict)
}

func expectAWGGrantStaleAssign(t *testing.T, f productAccessOperator, device awgdevices.Device, route panelapp.AWGPeerRoute, expectedVersion int64) {
	t.Helper()
	expectAWGGrantStatus(t, f, true, http.MethodPut, awgGrantPath(device.DeviceID), awgGrantPayload(route, expectedVersion), f.origin, http.StatusConflict)
}

// A permanent denial has the Go zero time persisted in PostgreSQL.
// Exercise both scopes with the operator API. A rejected replacement
// must leave the grant version usable by the following request.
func checkAWGGrantDenials(t *testing.T, f productAccessOperator, d awgdevices.Device, route panelapp.AWGPeerRoute, group uuid.UUID) int64 {
	var revision int64
	t.Helper()
	f.exec("INSERT INTO panel.product_access_products(product_id,version) VALUES($1,1)", route.ProductID)
	for _, scope := range []struct {
		target string
		id     uuid.UUID
	}{{"userId", d.OwnerID}, {"squadId", group}} {
		revision = awgGrantAssign(t, f, d, route, revision)
		path := "/api/product-access/assignments/" + uuid.NewString()
		deny := map[string]any{"productId": route.ProductID, scope.target: scope.id, "expectedVersion": 0, "denied": true, "revoked": false}
		expectAWGGrantStatus(t, f, true, http.MethodPut, path, deny, f.origin, http.StatusOK)
		revision++
		expectAWGGrantStaleAssign(t, f, d, route, revision)
		awgGrantRead(t, f, d, revision, "revoked")
		deny["expectedVersion"] = 1
		deny["revoked"] = true
		expectAWGGrantStatus(t, f, true, http.MethodPut, path, deny, f.origin, http.StatusOK)
		// No intervening sweep. The old decision must still be invalid.
		awgGrantRead(t, f, d, revision, "revoked")
	}
	return checkAWGGrantMembership(t, f, d, route, group, revision)
}
