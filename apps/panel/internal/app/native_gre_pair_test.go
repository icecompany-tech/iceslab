package app

import (
	"net/netip"
	"strconv"
	"strings"
	"testing"

	"github.com/google/uuid"
)

func TestNativeGREPairInput(t *testing.T) {
	const pairID = "abcdefab-cdef-4abc-8def-abcdefabcdef"
	const entryID = "bcdefabc-defa-4bcd-8efa-bcdefabcdefa"
	const exitID = "cdefabcd-efab-4cde-8fab-cdefabcdefab"
	approve := `{"action":"approve","expectedVersion":0,"entryNodeId":"` + entryID + `","entryOuter":"192.0.2.1","exitNodeId":"` + exitID + `","exitOuter":"192.0.2.2"}`
	revoke := `{"action":"revoke","expectedVersion":1}`
	type testCase struct {
		name, id, raw string
		want          bool
	}
	cases := []testCase{
		{"valid approve", pairID, approve, true},
		{"valid revoke", pairID, revoke, true},
		{"uppercase path UUID", strings.ToUpper(pairID), approve, false},
		{"noncanonical path UUID", "{" + pairID + "}", approve, false},
		{"uppercase node UUID", pairID, strings.Replace(approve, entryID, strings.ToUpper(entryID), 1), false},
		{"duplicate action", pairID, strings.Replace(approve, `"action":"approve"`, `"action":"approve","action":"approve"`, 1), false},
		{"duplicate expected version", pairID, strings.Replace(revoke, `"expectedVersion":1`, `"expectedVersion":1,"expectedVersion":1`, 1), false},
		{"case alias", pairID, strings.Replace(approve, `"entryNodeId"`, `"EntryNodeId"`, 1), false},
		{"null body approve", pairID, `null`, false},
		{"null body revoke", pairID, `null`, false},
		{"null endpoint", pairID, strings.Replace(approve, `"entryOuter":"192.0.2.1"`, `"entryOuter":null`, 1), false},
		{"extra key approve", pairID, strings.TrimSuffix(approve, "}") + `,"extra":1}`, false},
		{"extra key revoke", pairID, `{"action":"revoke","expectedVersion":1,"extra":1}`, false},
		{"trailing approve", pairID, approve + " {}", false},
		{"trailing revoke", pairID, revoke + " {}", false},
		{"unknown action approve", pairID, strings.Replace(approve, `"action":"approve"`, `"action":"other"`, 1), false},
		{"unknown action revoke", pairID, strings.Replace(revoke, `"action":"revoke"`, `"action":"other"`, 1), false},
		{"negative expected approve", pairID, strings.Replace(approve, `"expectedVersion":0`, `"expectedVersion":-1`, 1), false},
		{"zero expected revoke", pairID, strings.Replace(revoke, `"expectedVersion":1`, `"expectedVersion":0`, 1), false},
		{"unsafe expected approve", pairID, strings.Replace(approve, `"expectedVersion":0`, `"expectedVersion":9007199254740991`, 1), false},
		{"unsafe expected revoke", pairID, strings.Replace(revoke, `"expectedVersion":1`, `"expectedVersion":9007199254740991`, 1), false},
		{"unsafe expected above limit", pairID, strings.Replace(revoke, `"expectedVersion":1`, `"expectedVersion":`+strconv.FormatInt(9007199254740992, 10), 1), false},
		{"same node", pairID, strings.Replace(approve, exitID, entryID, 1), false},
		{"same outer", pairID, strings.Replace(approve, `"exitOuter":"192.0.2.2"`, `"exitOuter":"192.0.2.1"`, 1), false},
		{"noncanonical outer", pairID, strings.Replace(approve, `"entryOuter":"192.0.2.1"`, `"entryOuter":"192.0.2.01"`, 1), false},
		{"private outer", pairID, strings.Replace(approve, `"entryOuter":"192.0.2.1"`, `"entryOuter":"10.0.0.1"`, 1), true},
		{"IPv6 outer", pairID, strings.Replace(approve, `"entryOuter":"192.0.2.1"`, `"entryOuter":"2001:db8::1"`, 1), false},
		{"zero node", pairID, strings.Replace(approve, entryID, uuid.Nil.String(), 1), false},
		{"missing endpoint", pairID, strings.Replace(approve, `,"exitOuter":"192.0.2.2"`, "", 1), false},
	}
	for _, tc := range cases {
		got, ok := parseNativePair(&productAccessInput{ID: tc.id, RawBody: []byte(tc.raw)})
		if ok != tc.want {
			t.Fatalf("%s: parse ok=%t want %t", tc.name, ok, tc.want)
		}
		if !ok {
			continue
		}
		if tc.name == "valid approve" && got.expected != 0 {
			t.Fatalf("%s: expected version=%d", tc.name, got.expected)
		}
		if tc.name == "valid revoke" && got.expected != 1 {
			t.Fatalf("%s: expected version=%d", tc.name, got.expected)
		}
		if got.pair.ID != uuid.MustParse(pairID) {
			t.Fatalf("%s: pair id was not canonical", tc.name)
		}
		if tc.name == "valid approve" && (got.pair.Entry.NodeID != uuid.MustParse(entryID) || got.pair.Exit.NodeID != uuid.MustParse(exitID) ||
			got.pair.Entry.Outer != netip.MustParseAddr("192.0.2.1") || got.pair.Exit.Outer != netip.MustParseAddr("192.0.2.2")) {
			t.Fatal("valid approve pair was not decoded exactly")
		}
	}
}
