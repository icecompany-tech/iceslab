package parity_test

import (
	"net/http"
	"net/netip"
	"strings"
	"testing"

	"github.com/google/uuid"
	wire "github.com/icecompany-tech/iceslab/packages/contract"
)

func nativePairPath(id uuid.UUID) string {
	return "/api/product-access/native-gre-pairs/" + id.String()
}

func nativePairPayload(pair wire.NativeGREPair, expected int64) map[string]any {
	return map[string]any{
		"action":          "approve",
		"expectedVersion": expected,
		"entryNodeId":     pair.Entry.NodeID,
		"entryOuter":      pair.Entry.Outer,
		"exitNodeId":      pair.Exit.NodeID,
		"exitOuter":       pair.Exit.Outer,
	}
}

func nativePairRotatePayload(pair wire.NativeGREPair, expected int64) map[string]any {
	payload := nativePairPayload(pair, expected)
	payload["action"] = "rotate"
	return payload
}

func approveNativePair(t *testing.T, f productAccessOperator, pair wire.NativeGREPair, expected int64) int64 {
	t.Helper()
	status, body := f.request(t, true, http.MethodPut, nativePairPath(pair.ID), nativePairPayload(pair, expected), f.origin)
	if status != http.StatusOK {
		t.Fatalf("native GRE pair approve status %d", status)
	}
	got := readAWGGrantSnapshot(t, body)
	if got.Status != "approved" || got.Version != expected+1 {
		t.Fatalf("native GRE pair approve version/status %d/%s want %d/approved", got.Version, got.Status, expected+1)
	}
	return got.Version
}

func revokeNativePair(t *testing.T, f productAccessOperator, pair wire.NativeGREPair, expected int64) int64 {
	t.Helper()
	status, body := f.request(t, true, http.MethodPut, nativePairPath(pair.ID), map[string]any{
		"action": "revoke", "expectedVersion": expected,
	}, f.origin)
	if status != http.StatusOK {
		t.Fatalf("native GRE pair revoke status %d", status)
	}
	got := readAWGGrantSnapshot(t, body)
	if got.Status != "revoked" || got.Version != expected+1 {
		t.Fatalf("native GRE pair revoke version/status %d/%s want %d/revoked", got.Version, got.Status, expected+1)
	}
	return got.Version
}

func expectNativePairStatus(t *testing.T, f productAccessOperator, session bool, method, path string, body any, origin string, want int) {
	t.Helper()
	status, _ := f.request(t, session, method, path, body, origin)
	if status != want {
		t.Fatalf("native GRE pair %s %s status %d want %d", method, path, status, want)
	}
}

func rotateNativePair(t *testing.T, f productAccessOperator, pair wire.NativeGREPair, expected int64) int64 {
	t.Helper()
	status, body := f.request(t, true, http.MethodPut, nativePairPath(pair.ID), nativePairRotatePayload(pair, expected), f.origin)
	if status != http.StatusOK {
		t.Fatalf("native GRE pair rotate status %d", status)
	}
	got := readAWGGrantSnapshot(t, body)
	if got.Status != "revoked" || got.Version != expected+1 {
		t.Fatalf("native GRE pair rotate version/status %d/%s want %d/revoked", got.Version, got.Status, expected+1)
	}
	return got.Version
}

func checkPairRotation(t *testing.T, f productAccessOperator, pair wire.NativeGREPair, version int64) {
	t.Helper()
	if version <= 0 {
		t.Fatal("native GRE pair rotation requires a positive version")
	}
	expectNativePairStatus(t, f, true, http.MethodPut, nativePairPath(pair.ID), nativePairRotatePayload(pair, 0), f.origin, http.StatusBadRequest)
	expectNativePairStatus(t, f, true, http.MethodPut, nativePairPath(pair.ID), nativePairRotatePayload(pair, version), f.origin, http.StatusConflict)
	version = revokeNativePair(t, f, pair, version)
	expectNativePairStatus(t, f, true, http.MethodPut, nativePairPath(pair.ID), nativePairRotatePayload(pair, version), f.origin, http.StatusConflict)
	otherNode := pair
	otherNode.Exit.NodeID = uuid.New()
	expectNativePairStatus(t, f, true, http.MethodPut, nativePairPath(pair.ID), nativePairRotatePayload(otherNode, version), f.origin, http.StatusConflict)
	rotated := pair
	rotated.Entry.Outer = netip.MustParseAddr("192.0.2.99")
	rotated.Exit.Outer = netip.MustParseAddr("192.0.2.100")
	version = rotateNativePair(t, f, rotated, version)
	expectNativePairStatus(t, f, true, http.MethodPut, nativePairPath(pair.ID), nativePairPayload(pair, version), f.origin, http.StatusConflict)
	version = approveNativePair(t, f, rotated, version)
	_ = revokeNativePair(t, f, rotated, version)
}

func checkNativePairControls(t *testing.T, f productAccessOperator, pair wire.NativeGREPair) int64 {
	missing := uuid.New()
	status, body := f.request(t, true, http.MethodGet, nativePairPath(missing), nil, f.origin)
	if status != http.StatusOK {
		t.Fatalf("missing native GRE pair GET status %d", status)
	}
	if got := readAWGGrantSnapshot(t, body); got.Version != 0 || got.Status != "unassigned" {
		t.Fatalf("missing native GRE pair state %d/%s", got.Version, got.Status)
	}
	expectNativePairStatus(t, f, false, http.MethodGet, nativePairPath(missing), nil, f.origin, http.StatusUnauthorized)
	expectNativePairStatus(t, f, true, http.MethodPut, nativePairPath(pair.ID), nativePairPayload(pair, 0), "https://foreign.example.test", http.StatusForbidden)

	sameNode := pair
	sameNode.Entry.NodeID = sameNode.Exit.NodeID
	expectNativePairStatus(t, f, true, http.MethodPut, nativePairPath(pair.ID), nativePairPayload(sameNode, 0), f.origin, http.StatusBadRequest)
	sameAddress := pair
	sameAddress.Exit.Outer = sameAddress.Entry.Outer
	expectNativePairStatus(t, f, true, http.MethodPut, nativePairPath(pair.ID), nativePairPayload(sameAddress, 0), f.origin, http.StatusBadRequest)
	alias := nativePairPayload(pair, 0)
	aliasID := strings.ToUpper(pair.Entry.NodeID.String())
	if aliasID == pair.Entry.NodeID.String() {
		aliasID = "ABCDEFAB-CDEF-4ABC-8DEF-ABCDEFABCDEF"
	}
	alias["entryNodeId"] = aliasID
	expectNativePairStatus(t, f, true, http.MethodPut, nativePairPath(pair.ID), alias, f.origin, http.StatusBadRequest)
	badAddress := nativePairPayload(pair, 0)
	badAddress["entryOuter"] = "192.0.2.01"
	expectNativePairStatus(t, f, true, http.MethodPut, nativePairPath(pair.ID), badAddress, f.origin, http.StatusBadRequest)
	unknownNode := pair
	unknownNode.Entry.NodeID = uuid.New()
	expectNativePairStatus(t, f, true, http.MethodPut, nativePairPath(pair.ID), nativePairPayload(unknownNode, 0), f.origin, http.StatusConflict)

	version := approveNativePair(t, f, pair, 0)
	status, body = f.request(t, true, http.MethodGet, nativePairPath(pair.ID), nil, f.origin)
	if status != http.StatusOK {
		t.Fatalf("approved native GRE pair GET status %d", status)
	}
	if got := readAWGGrantSnapshot(t, body); got.Version != version || got.Status != "approved" {
		t.Fatalf("approved native GRE pair state %d/%s", got.Version, got.Status)
	}
	expectNativePairStatus(t, f, true, http.MethodPut, nativePairPath(pair.ID), nativePairPayload(pair, version), f.origin, http.StatusConflict)
	duplicate := pair
	duplicate.ID = uuid.New()
	expectNativePairStatus(t, f, true, http.MethodPut, nativePairPath(duplicate.ID), nativePairPayload(duplicate, 0), f.origin, http.StatusConflict)
	expectNativePairStatus(t, f, true, http.MethodPut, nativePairPath(pair.ID), map[string]any{"action": "revoke", "expectedVersion": 0}, f.origin, http.StatusBadRequest)
	expectNativePairStatus(t, f, true, http.MethodPut, nativePairPath(pair.ID), map[string]any{"action": "revoke", "expectedVersion": version + 1}, f.origin, http.StatusConflict)
	version = revokeNativePair(t, f, pair, version)
	status, body = f.request(t, true, http.MethodGet, nativePairPath(pair.ID), nil, f.origin)
	if status != http.StatusOK {
		t.Fatalf("revoked native GRE pair GET status %d", status)
	}
	if got := readAWGGrantSnapshot(t, body); got.Version != version || got.Status != "revoked" {
		t.Fatalf("revoked native GRE pair state %d/%s", got.Version, got.Status)
	}
	replaced := pair
	replaced.Entry.Outer = netip.MustParseAddr("192.0.2.99")
	expectNativePairStatus(t, f, true, http.MethodPut, nativePairPath(pair.ID), nativePairPayload(replaced, version), f.origin, http.StatusConflict)
	newVersion := approveNativePair(t, f, pair, version)
	expectNativePairStatus(t, f, true, http.MethodPut, nativePairPath(pair.ID), map[string]any{"action": "revoke", "expectedVersion": 1}, f.origin, http.StatusConflict)
	return newVersion
}
