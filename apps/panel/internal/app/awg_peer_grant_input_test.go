package app

import (
	"strconv"
	"strings"
	"testing"
)

func TestAWGPeerGrantInput(t *testing.T) {
	const deviceID = "abcdefab-cdef-4abc-8def-abcdefabcdef"
	const bindingID = "bcdefabc-defa-4bcd-8efa-bcdefabcdefa"
	const leaseID = "cdefabcd-efab-4cde-8fab-cdefabcdefab"
	assign := `{"action":"assign","expectedVersion":0,"deviceRevision":1,"deliveryRevision":2,"bindingId":"` + bindingID + `","leaseId":"` + leaseID + `","leaseVersion":3}`
	revoke := `{"action":"revoke","expectedVersion":1}`
	type testCase struct {
		name, id, raw string
		assign, want  bool
	}
	cases := []testCase{
		{"valid assign", deviceID, assign, true, true},
		{"valid revoke", deviceID, revoke, false, true},
		{"assign uppercase UUID", deviceID, strings.Replace(assign, bindingID, strings.ToUpper(bindingID), 1), true, false},
		{"revoke uppercase path UUID", strings.ToUpper(deviceID), revoke, false, false},
		{"assign noncanonical path UUID", "{" + deviceID + "}", assign, true, false},
		{"revoke noncanonical path UUID", deviceID[:35], revoke, false, false},
		{"assign duplicate key", deviceID, strings.Replace(assign, `"action":"assign"`, `"action":"assign","action":"assign"`, 1), true, false},
		{"revoke duplicate key", deviceID, strings.Replace(revoke, `"expectedVersion":1`, `"expectedVersion":1,"expectedVersion":1`, 1), false, false},
		{"assign case alias", deviceID, strings.Replace(assign, `"bindingId"`, `"BindingId"`, 1), true, false},
		{"revoke case alias", deviceID, strings.Replace(revoke, `"action"`, `"Action"`, 1), false, false},
		{"assign null field", deviceID, strings.Replace(assign, `"leaseId":"`+leaseID+`"`, `"leaseId":null`, 1), true, false},
		{"revoke null field", deviceID, `{"action":null,"expectedVersion":1}`, false, false},
		{"assign null body", deviceID, `null`, true, false},
		{"revoke null body", deviceID, `null`, false, false},
		{"assign unknown action", deviceID, strings.Replace(assign, `"action":"assign"`, `"action":"other"`, 1), true, false},
		{"revoke unknown action", deviceID, strings.Replace(revoke, `"action":"revoke"`, `"action":"other"`, 1), false, false},
		{"assign extra key", deviceID, strings.TrimSuffix(assign, "}") + `,"extra":1}`, true, false},
		{"revoke extra key", deviceID, `{"action":"revoke","expectedVersion":1,"extra":1}`, false, false},
		{"assign trailing JSON", deviceID, assign + " {}", true, false},
		{"revoke trailing JSON", deviceID, revoke + " {}", false, false},
		{"assign negative expected version", deviceID, strings.Replace(assign, `"expectedVersion":0`, `"expectedVersion":-1`, 1), true, false},
		{"revoke zero expected version", deviceID, strings.Replace(revoke, `"expectedVersion":1`, `"expectedVersion":0`, 1), false, false},
		{"assign zero device revision", deviceID, strings.Replace(assign, `"deviceRevision":1`, `"deviceRevision":0`, 1), true, false},
		{"assign zero delivery revision", deviceID, strings.Replace(assign, `"deliveryRevision":2`, `"deliveryRevision":0`, 1), true, false},
		{"assign zero lease version", deviceID, strings.Replace(assign, `"leaseVersion":3`, `"leaseVersion":0`, 1), true, false},
		{"assign negative device revision", deviceID, strings.Replace(assign, `"deviceRevision":1`, `"deviceRevision":-1`, 1), true, false},
		{"assign negative delivery revision", deviceID, strings.Replace(assign, `"deliveryRevision":2`, `"deliveryRevision":-1`, 1), true, false},
		{"assign negative lease version", deviceID, strings.Replace(assign, `"leaseVersion":3`, `"leaseVersion":-1`, 1), true, false},
		{"assign unsafe expected version", deviceID, strings.Replace(assign, `"expectedVersion":0`, `"expectedVersion":9007199254740991`, 1), true, false},
		{"revoke unsafe expected version", deviceID, strings.Replace(revoke, `"expectedVersion":1`, `"expectedVersion":9007199254740991`, 1), false, false},
		{"assign maximum exact device revision", deviceID, strings.Replace(assign, `"deviceRevision":1`, `"deviceRevision":9007199254740991`, 1), true, true},
		{"assign unsafe device revision", deviceID, strings.Replace(assign, `"deviceRevision":1`, `"deviceRevision":9007199254740992`, 1), true, false},
		{"assign maximum exact delivery revision", deviceID, strings.Replace(assign, `"deliveryRevision":2`, `"deliveryRevision":9007199254740991`, 1), true, true},
		{"assign unsafe delivery revision", deviceID, strings.Replace(assign, `"deliveryRevision":2`, `"deliveryRevision":9007199254740992`, 1), true, false},
		{"assign maximum exact lease version", deviceID, strings.Replace(assign, `"leaseVersion":3`, `"leaseVersion":9007199254740991`, 1), true, true},
		{"assign unsafe lease version", deviceID, strings.Replace(assign, `"leaseVersion":3`, `"leaseVersion":9007199254740992`, 1), true, false},
		{"assign unsafe version above limit", deviceID, strings.Replace(assign, `"deviceRevision":1`, `"deviceRevision":`+strconv.FormatInt(9007199254740992, 10), 1), true, false},
		{"revoke unsafe version above limit", deviceID, strings.Replace(revoke, `"expectedVersion":1`, `"expectedVersion":9007199254740992`, 1), false, false},
	}
	for _, tc := range cases {
		change, got := parseAWGPeerGrant(&productAccessInput{ID: tc.id, RawBody: []byte(tc.raw)})
		if got && change.grant.Revoked == tc.assign {
			t.Fatal("incorrect grant action")
		}
		if got != tc.want {
			t.Fatalf("%s: parse ok=%t want %t", tc.name, got, tc.want)
		}
	}
}
