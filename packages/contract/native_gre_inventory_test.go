package contract

import (
	"encoding/json"
	"errors"
	"net/netip"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
)

func TestNativeGREInventoryDecode(t *testing.T) {
	now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	node := uuid.MustParse("abcdefab-cdef-4abc-8def-abcdefabcdef")
	generation := uuid.MustParse("bcdefabc-defa-4bcd-8efa-bcdefabcdefa")
	base := NativeGREInventory{
		Schema: 1, NodeID: node, Generation: generation, Revision: "7", ObservedAt: now.Add(-time.Second), NativeGREv1: true,
		Resources: NativeGRELocalResources{
			NodeID:    node,
			Tunnels:   []NativeGRETunnelClaim{{LocalOuter: netip.MustParseAddr("192.0.2.1"), RemoteOuter: netip.MustParseAddr("192.0.2.2"), Key: 7}},
			Routes:    []netip.Prefix{netip.MustParsePrefix("10.77.0.0/24")},
			Addresses: []netip.Addr{netip.MustParseAddr("192.0.2.1")},
			SNAT:      []netip.Addr{netip.MustParseAddr("192.0.2.3")}, AssignedSNAT: []netip.Addr{netip.MustParseAddr("192.0.2.3")},
			Tables: []uint32{1001}, Priorities: []uint32{2001},
		},
	}
	body, err := json.Marshal(base)
	if err != nil {
		t.Fatal(err)
	}
	got, err := DecodeNativeGREInventory(body, node, now)
	if err != nil || !reflect.DeepEqual(got, base) {
		t.Fatalf("canonical inventory roundtrip failed: %v", err)
	}
	empty := base
	empty.Resources.Tunnels = []NativeGRETunnelClaim{}
	empty.Resources.Routes = []netip.Prefix{}
	empty.Resources.Addresses = []netip.Addr{}
	empty.Resources.SNAT = []netip.Addr{}
	empty.Resources.AssignedSNAT = []netip.Addr{}
	empty.Resources.Tables = []uint32{}
	empty.Resources.Priorities = []uint32{}
	emptyBody, err := json.Marshal(empty)
	if err != nil {
		t.Fatal(err)
	}
	decodedEmpty, err := DecodeNativeGREInventory(emptyBody, node, now)
	if err != nil || !reflect.DeepEqual(decodedEmpty, empty) {
		t.Fatalf("empty inventory arrays were not preserved: %v", err)
	}

	observed := base.ObservedAt.Format(time.RFC3339Nano)
	route := `"routes":["10.77.0.0/24"]`
	cases := []struct {
		name     string
		body     []byte
		expected uuid.UUID
	}{
		{"wrong node id", bytesReplace(body, `"nodeId":"`+node.String()+`"`, `"nodeId":"`+uuid.NewString()+`"`), node},
		{"wrong generation", bytesReplace(body, `"generation":"`+generation.String()+`"`, `"generation":"`+uuid.Nil.String()+`"`), node},
		{"zero revision", bytesReplace(body, `"revision":"7"`, `"revision":"0"`), node},
		{"noncanonical revision", bytesReplace(body, `"revision":"7"`, `"revision":"07"`), node},
		{"non UTC time", bytesReplace(body, observed, now.Add(-time.Second).Format("2006-01-02T15:04:05+03:00")), node},
		{"future time", bytesReplace(body, observed, now.Add(time.Second).Format(time.RFC3339Nano)), node},
		{"expiry at fifteen seconds", bytesReplace(body, observed, now.Add(-NativeGREInventoryMaxAge).Format(time.RFC3339Nano)), node},
		{"unknown root field", bytesReplace(body, `{`, `{"extra":0,`), node},
		{"duplicate root field", bytesReplace(body, `"schema":1`, `"schema":1,"schema":1`), node},
		{"escaped duplicate alias", bytesReplace(body, `"nodeId":"`+node.String()+`"`, `"nodeId":"`+node.String()+`","\u006eodeId":"`+node.String()+`"`), node},
		{"null root field", bytesReplace(body, `"nativeGREv1":true`, `"nativeGREv1":null`), node},
		{"unknown resource field", bytesReplace(body, `"tables":[1001]`, `"tables":[1001],"extra":[]`), node},
		{"null integer", bytesReplace(body, `"tables":[1001]`, `"tables":[null]`), node},
		{"duplicate tunnel field", bytesReplace(body, `"key":7`, `"key":7,"key":7`), node},
		{"missing tunnel field", bytesReplace(body, `,"key":7`, ""), node},
		{"missing route array", bytesReplace(body, `,`+route, ""), node},
		{"null route array", bytesReplace(body, route, `"routes":null`), node},
		{"null address array", bytesReplace(body, `"addresses":["192.0.2.1"]`, `"addresses":null`), node},
		{"trailing JSON", append(body, []byte(`{}`)...), node},
	}
	managed := empty
	owned := base.Resources
	owned.AssignedSNAT = []netip.Addr{}
	claim := NativeGREManagedClaim{LinkID: uuid.New(), AttemptID: uuid.New(), Revision: "4", PlanSHA256: strings.Repeat("ab", 32), Resources: owned}
	managed.Managed = []NativeGREManagedClaim{claim}
	encoded, err := json.Marshal(managed)
	if err != nil {
		t.Fatal(err)
	}
	round, err := DecodeNativeGREInventory(encoded, node, now)
	if err != nil || !reflect.DeepEqual(round, managed) {
		t.Fatal("managed claim did not round trip")
	}
	for _, bad := range []string{
		strings.Replace(string(encoded), `"linkId":`, `"linkId":null,"linkId":`, 1),
		strings.Replace(string(encoded), `"tables":[1001]`, `"tables":[null]`, 1),
		strings.Replace(string(encoded), claim.PlanSHA256, strings.ToUpper(claim.PlanSHA256), 1),
		strings.Replace(string(encoded), `"assignedSnat":[]`, `"assignedSnat":["192.0.2.3"]`, 1),
		strings.Replace(string(encoded), `"key":7`, `"key":7,"extra":true`, 1),
	} {
		if partial, err := DecodeNativeGREInventory([]byte(bad), node, now); !errors.Is(err, ErrNativeGREInvalid) || !reflect.DeepEqual(partial, NativeGREInventory{}) {
			t.Fatal("invalid managed claim accepted")
		}
	}
	until := now.Add(5 * time.Second)
	managed.Managed[0].ActiveUntil = &until
	live, err := json.Marshal(managed)
	if err != nil {
		t.Fatal(err)
	}
	decoded, err := DecodeNativeGREInventory(live, node, now)
	if err != nil || !reflect.DeepEqual(decoded, managed) {
		t.Fatal("active permit did not round trip")
	}
	if partial, err := DecodeNativeGREInventory(live, node, until); !errors.Is(err, ErrNativeGREInvalid) || !reflect.DeepEqual(partial, NativeGREInventory{}) {
		t.Fatal("permit valid at expiry")
	}
	field := `"activeUntil":"2026-12-27T12:00:05Z"`
	for _, replacement := range []string{
		"\"activeUntil\":null",
		field + "," + field,
		strings.Replace(field, "05Z", "05+00:00", 1),
		strings.Replace(field, "05Z", "05.000Z", 1),
		strings.Replace(field, "05Z", "05.500Z", 1),
		strings.Replace(field, "05Z", "00Z", 1),
		strings.Replace(field, "2026", "2027", 1),
	} {
		bad := bytesReplace(live, field, replacement)
		if partial, err := DecodeNativeGREInventory(bad, node, now); !errors.Is(err, ErrNativeGREInvalid) || !reflect.DeepEqual(partial, NativeGREInventory{}) {
			t.Fatalf("accepted invalid permit %s", replacement)
		}
	}
	managed.Retained = managed.Managed
	managed.Managed = nil
	bad, err := json.Marshal(managed)
	if err != nil {
		t.Fatal(err)
	}
	if partial, err := DecodeNativeGREInventory(bad, node, now); !errors.Is(err, ErrNativeGREInvalid) || !reflect.DeepEqual(partial, NativeGREInventory{}) {
		t.Fatal("retained permit accepted")
	}
	zero := NativeGREInventory{}
	for _, tc := range cases {
		got, err := DecodeNativeGREInventory(tc.body, tc.expected, now)
		if !errors.Is(err, ErrNativeGREInvalid) || !reflect.DeepEqual(got, zero) {
			t.Fatalf("%s: invalid inventory was not rejected atomically: %v", tc.name, err)
		}
	}
}

func TestNativeGREInventoryRetainedDecode(t *testing.T) {
	now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	node := uuid.MustParse("abcdefab-cdef-4abc-8def-abcdefabcdef")
	empty := NativeGRELocalResources{
		NodeID: node, Tunnels: []NativeGRETunnelClaim{}, Routes: []netip.Prefix{},
		Addresses: []netip.Addr{}, SNAT: []netip.Addr{}, AssignedSNAT: []netip.Addr{},
		Tables: []uint32{}, Priorities: []uint32{},
	}
	retained := NativeGREManagedClaim{
		LinkID:    uuid.MustParse("00000000-0000-4000-8000-000000000001"),
		AttemptID: uuid.MustParse("00000000-0000-4000-8000-000000000002"),
		Revision:  "4", PlanSHA256: strings.Repeat("ab", 32), Resources: empty,
	}
	retained.Resources.Tunnels = []NativeGRETunnelClaim{{
		LocalOuter: netip.MustParseAddr("192.0.2.1"), RemoteOuter: netip.MustParseAddr("192.0.2.2"), Key: 7,
	}}
	retained.Resources.Addresses = []netip.Addr{netip.MustParseAddr("10.77.0.1")}
	retained.Resources.Routes = []netip.Prefix{netip.MustParsePrefix("10.82.1.0/24"), netip.MustParsePrefix("10.82.2.9/32")}

	managed := retained
	managed.LinkID = uuid.MustParse("00000000-0000-4000-8000-000000000003")
	managed.Resources.Tables = []uint32{257}
	managed.Resources.Priorities = []uint32{1701}
	base := NativeGREInventory{
		Schema: NativeGREInventorySchema, NodeID: node,
		Generation: uuid.MustParse("bcdefabc-defa-4bcd-8efa-bcdefabcdefa"),
		Revision:   "7", ObservedAt: now.Add(-time.Second), NativeGREv1: true, Resources: empty,
	}
	retainedOnly := base
	retainedOnly.Retained = []NativeGREManagedClaim{retained}
	withManaged := base
	retainedExit := retained
	retainedExit.Resources.SNAT = []netip.Addr{netip.MustParseAddr("198.51.100.1"), netip.MustParseAddr("198.51.100.2")}
	withManaged.Retained = []NativeGREManagedClaim{retainedExit}
	withManaged.Managed = []NativeGREManagedClaim{managed}

	marshal := func(value any) []byte {
		t.Helper()
		body, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		return body
	}
	emptyRetained := base
	emptyRetained.Retained = []NativeGREManagedClaim{}
	for _, tc := range []struct {
		name string
		want NativeGREInventory
		body []byte
	}{
		{name: "retained only", want: retainedOnly, body: marshal(retainedOnly)},
		{name: "retained exit with managed", want: withManaged, body: marshal(withManaged)},
		{name: "explicit empty retained", want: emptyRetained, body: bytesReplace(marshal(base), "{", `{"retained":[],`)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := DecodeNativeGREInventory(tc.body, node, now)
			if err != nil || !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("retained inventory roundtrip failed: %v", err)
			}
		})
	}

	body := marshal(retainedOnly)
	claim := string(marshal(retained))
	resources := string(marshal(retained.Resources))
	retainedField := `"retained":[` + claim + `]`
	replaceClaim := func(old, replacement string) []byte {
		t.Helper()
		changed := strings.Replace(claim, old, replacement, 1)
		if changed == claim {
			t.Fatalf("test did not change retained claim field %q", old)
		}
		return bytesReplace(body, claim, changed)
	}
	assertRejected := func(t *testing.T, body []byte) {
		t.Helper()
		got, err := DecodeNativeGREInventory(body, node, now)
		if !errors.Is(err, ErrNativeGREInvalid) || !reflect.DeepEqual(got, NativeGREInventory{}) {
			t.Fatalf("invalid retained inventory was not rejected atomically: %v", err)
		}
	}
	duplicateBoth := withManaged
	conflictingManaged := managed
	conflictingManaged.LinkID = retained.LinkID
	conflictingManaged.AttemptID = uuid.MustParse("00000000-0000-4000-8000-000000000004")
	duplicateBoth.Managed = []NativeGREManagedClaim{conflictingManaged}
	duplicateRetained := retainedOnly
	duplicateRetained.Retained = []NativeGREManagedClaim{retained, retained}
	duplicateManaged := withManaged
	duplicateManaged.Managed = []NativeGREManagedClaim{managed, managed}

	for _, tc := range []struct {
		name string
		body []byte
	}{
		{"same link in retained and managed", marshal(duplicateBoth)},
		{"duplicate retained link", marshal(duplicateRetained)},
		{"duplicate managed link", marshal(duplicateManaged)},
		{"null retained array", bytesReplace(body, retainedField, `"retained":null`)},
		{"null retained claim", bytesReplace(body, retainedField, `"retained":[null]`)},
		{"duplicate root retained", bytesReplace(body, retainedField, retainedField+`,"\u0072etained":[]`)},
		{"extra retained field", replaceClaim(`{"linkId":`, `{"extra":true,"linkId":`)},
		{"duplicate claim field", replaceClaim(`"revision":"4"`, `"revision":"4","revision":"4"`)},
		{"null claim field", replaceClaim(`"revision":"4"`, `"revision":null`)},
		{"missing routes array", replaceClaim(`,"routes":["10.82.1.0/24","10.82.2.9/32"]`, "")},
		{"missing assigned SNAT array", replaceClaim(`,"assignedSnat":[]`, "")},
		{"null resources", replaceClaim(resources, "null")},
		{"resources is an array", replaceClaim(resources, "[]")},
		{"resources extra field", replaceClaim(`"tables":[]`, `"tables":[],"extra":[]`)},
		{"resources duplicate array", replaceClaim(`"priorities":[]`, `"priorities":[],"priorities":[]`)},
		{"null resource array", replaceClaim(`"tables":[]`, `"tables":null`)},
		{"null route item", replaceClaim(`"routes":["10.82.1.0/24","10.82.2.9/32"]`, `"routes":[null,"10.82.2.9/32"]`)},
		{"null tunnel key", replaceClaim(`"key":7`, `"key":null`)},
		{"zero tunnel key", replaceClaim(`"key":7`, `"key":0`)},
		{"coincident tunnel endpoints", replaceClaim(`"remoteOuter":"192.0.2.2"`, `"remoteOuter":"192.0.2.1"`)},
		{"no tunnel", replaceClaim(`"tunnels":[{"localOuter":"192.0.2.1","remoteOuter":"192.0.2.2","key":7}]`, `"tunnels":[]`)},
		{"extra inner address", replaceClaim(`"addresses":["10.77.0.1"]`, `"addresses":["10.77.0.1","10.77.0.2"]`)},
		{"unmasked selector", replaceClaim(`"10.82.1.0/24"`, `"10.82.1.7/24"`)},
		{"no selector", replaceClaim(`"routes":["10.82.1.0/24","10.82.2.9/32"]`, `"routes":[]`)},
		{"partial SNAT geometry", replaceClaim(`"snat":[]`, `"snat":["198.51.100.1"]`)},
		{"eligible SNAT on retained owner", replaceClaim(`"assignedSnat":[]`, `"assignedSnat":["198.51.100.1"]`)},
		{"retained routing table", replaceClaim(`"tables":[]`, `"tables":[257]`)},
		{"retained policy priority", replaceClaim(`"priorities":[]`, `"priorities":[1701]`)},
		{"wrong resource node", replaceClaim(node.String(), managed.LinkID.String())},
	} {
		t.Run(tc.name, func(t *testing.T) { assertRejected(t, tc.body) })
	}
}

func bytesReplace(body []byte, old, new string) []byte {
	return []byte(strings.Replace(string(body), old, new, 1))
}
