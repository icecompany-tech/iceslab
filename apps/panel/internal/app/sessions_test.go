package app

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/google/uuid"
	subscribers "github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/contract"
)

func TestSessionRow(t *testing.T) {
	goodX := json.RawMessage(`{"email":"u@example.test","address":"192.0.2.1","lastSeen":12,"removed":false,"sentinel":"drop"}`)
	goodH := json.RawMessage(`{"userId":"u","startedAt":"2026-12-12T00:00:00Z","lastActiveAt":"2026-12-12T00:01:00Z","bytes":"12","removed":false,"address":42}`)
	if row, ok := sessionRow(goodX, false); !ok || row["sentinel"] != nil || row["address"] != "192.0.2.1" {
		t.Fatalf("xray projection: %#v %v", row, ok)
	}
	if row, ok := sessionRow(goodH, true); !ok || row["address"] != nil || row["bytes"] != "12" {
		t.Fatalf("hysteria projection: %#v %v", row, ok)
	}
	for _, raw := range []json.RawMessage{json.RawMessage(`null`), json.RawMessage(`{"email":"u","address":42,"lastSeen":1,"removed":false}`), json.RawMessage(`{"email":"u","address":"1.1.1.1","lastSeen":-1,"removed":false}`), json.RawMessage(`{"userId":"u","startedAt":"x","lastActiveAt":"y","bytes":4,"removed":false}`)} {
		if _, ok := sessionRow(raw, false); ok {
			t.Fatalf("accepted invalid xray: %s", raw)
		}
	}
	for _, raw := range []json.RawMessage{
		json.RawMessage(`{"email":"u","address":"1.1.1.1","lastSeen":253402300800,"removed":false}`),
		json.RawMessage(`{"email":"u","address":"not-ip","lastSeen":1,"removed":false}`),
		json.RawMessage(`{"email":"u","address":"1.1.1.1","lastSeen":1.5,"removed":false}`),
		json.RawMessage(`{"userId":"u","startedAt":"x","lastActiveAt":"2026-12-12T00:01:00Z","bytes":"1","removed":false}`),
		json.RawMessage(`{"userId":"u","startedAt":"2026-12-12T00:00:00Z","lastActiveAt":"2026-12-12T00:01:00Z","bytes":"123456789012345678901","removed":false}`),
	} {
		if _, ok := sessionRow(raw, strings.Contains(string(raw), "userId")); ok {
			t.Fatalf("accepted invalid session row: %s", raw)
		}
	}
	for _, stamp := range []string{"2026-12-12T10:20Z", "2026-12-12T10:20:00+01:00", "2026-12-12T10:20:00,1Z"} {
		raw := json.RawMessage(`{"userId":"u","startedAt":"` + stamp + `","lastActiveAt":"2026-12-12T10:21:00Z","bytes":"1","removed":false}`)
		if _, ok := sessionRow(raw, true); ok {
			t.Fatalf("accepted non-canonical UTC timestamp %s", stamp)
		}
	}
	for _, count := range []int{128, 129} {
		uid := strings.Repeat("🙂", count)
		raw := json.RawMessage(`{"userId":"` + uid + `","startedAt":"2026-12-12T10:20:00Z","lastActiveAt":"2026-12-12T10:21:00Z","bytes":"1","removed":false}`)
		_, ok := sessionRow(raw, true)
		if ok != (count == 128) {
			t.Fatalf("emoji length %d accepted=%v", count, ok)
		}
		email := strings.Repeat("🙂", count)
		xray := json.RawMessage(`{"email":"` + email + `","address":"1.1.1.1","lastSeen":1,"removed":false}`)
		_, ok = sessionRow(xray, false)
		if ok != (count == 128) {
			t.Fatalf("emoji email length %d accepted=%v", count, ok)
		}
	}
}

func TestApplySessionPerson(t *testing.T) {
	id := uuid.New()
	row := map[string]any{"email": "alice", "address": "192.0.2.1"}
	applySessionPerson(row, map[string]subscribers.Person{"alice": {ID: id, Username: "alice"}})
	if row["userId"] != id || row["username"] != "alice" {
		t.Fatalf("mapped row = %#v", row)
	}
	unknown := map[string]any{"email": "missing"}
	applySessionPerson(unknown, map[string]subscribers.Person{})
	if unknown["userId"] != nil || unknown["username"] != nil {
		t.Fatalf("unknown user was mapped: %#v", unknown)
	}
}

func TestDecorateSessionRow(t *testing.T) {
	x := map[string]any{"lastSeen": float64(1)}
	decorateSessionRow(x, false, "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", "2026-12-12T00:00:00.000Z")
	if x["engine"] != "xray" || x["lastSeen"] != "1970-01-01T00:00:01.000Z" || x["ticket"] == nil || x["observedAt"] == nil {
		t.Fatalf("xray row = %#v", x)
	}
	h := map[string]any{"lastActiveAt": "2026-12-12T00:01:00Z"}
	decorateSessionRow(h, true, "ignored", "2026-12-12T00:00:00.000Z")
	if h["engine"] != "hysteria" || h["ticket"] != nil || h["lastSeen"] != "2026-12-12T00:01:00Z" || h["lastActiveAt"] != nil || h["email"] != nil || h["address"] != nil {
		t.Fatalf("hysteria row = %#v", h)
	}
}

func TestLegacySessionRow(t *testing.T) {
	id := uuid.New()
	row := legacySessionRow(id, "node", "alice", "2026-12-12T00:00:00.000Z", map[string]subscribers.Person{"alice": {ID: id, Username: "alice"}})
	if row["userId"] != id || row["username"] != "alice" || row["engine"] != nil || row["nodeId"] != id || row["nodeName"] != "node" || row["observedAt"] != "2026-12-12T00:00:00.000Z" || row["email"] != nil || row["address"] != nil || row["lastSeen"] != nil {
		t.Fatalf("legacy row = %#v", row)
	}
}
