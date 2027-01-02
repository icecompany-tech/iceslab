package app

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/catalog/bindings"
	catalog "github.com/icecompany-tech/iceslab/apps/panel/internal/catalog/contract"
	fleet "github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/contract"
)

type projectionProfiles struct{ rows []catalog.Profile }

func (p projectionProfiles) List(context.Context, catalog.ProfileFilter) ([]catalog.Profile, error) {
	return p.rows, nil
}

type projectionBindings struct{ rows []bindings.Row }

func (b projectionBindings) Bindings(context.Context, *uuid.UUID, *uuid.UUID) ([]bindings.Row, error) {
	return b.rows, nil
}

type projectionHosts struct{ rows []catalog.Host }

func (h projectionHosts) List(context.Context, catalog.HostFilter) ([]catalog.Host, error) {
	return h.rows, nil
}

type projectionNodes struct{ rows map[uuid.UUID]fleet.NodeRow }

func (n projectionNodes) LiveAddresses(_ context.Context, ids []uuid.UUID) (map[uuid.UUID]string, error) {
	out := make(map[uuid.UUID]string, len(ids))
	for _, id := range ids {
		if row, ok := n.rows[id]; ok {
			out[id] = row.Address
		}
	}
	return out, nil
}

func (n projectionNodes) Names(_ context.Context, ids []uuid.UUID) (map[uuid.UUID]string, error) {
	out := make(map[uuid.UUID]string, len(ids))
	for _, id := range ids {
		if row, ok := n.rows[id]; ok {
			out[id] = row.Name
		}
	}
	return out, nil
}

func TestProfileConnectProjectionUsesEnabledHostsAndFallbacks(t *testing.T) {
	profileID, bindingID, secondBindingID := uuid.New(), uuid.New(), uuid.New()
	nodeID, deletedNodeID := uuid.New(), uuid.New()
	hostA, hostB := uuid.New(), uuid.New()
	base := time.Date(2026, 12, 12, 12, 0, 0, 0, time.UTC)
	publicPort := int32(9443)
	projection := &profileConnectProjection{
		profiles: projectionProfiles{rows: []catalog.Profile{{ID: profileID, Protocol: "xray", Config: json.RawMessage(`{"realityServerNames":["sni.example"],"realityDest":"cdn.example:443","realityPrivateKey":"sentinel-secret"}`)}}},
		bindings: projectionBindings{rows: []bindings.Row{
			{ID: bindingID, ProfileID: profileID, NodeID: nodeID, Port: 443, PublicPort: &publicPort, Enabled: true},
			{ID: secondBindingID, ProfileID: profileID, NodeID: deletedNodeID, Port: 8443, Enabled: true},
		}},
		hosts: projectionHosts{rows: []catalog.Host{
			{ID: hostA, BindingID: bindingID, Priority: 2, Remark: "late", Enabled: true, CreatedAt: base},
			{ID: hostB, BindingID: bindingID, Priority: 1, Remark: "front", Enabled: true, AddressOverride: stringPtr("front.example"), PortOverride: int32Ptr(443), SniOverride: stringPtr("front.sni"), CreatedAt: base},
			{ID: uuid.New(), BindingID: bindingID, Priority: 0, Enabled: false, Remark: "off"},
		}},
		nodes: projectionNodes{rows: map[uuid.UUID]fleet.NodeRow{
			nodeID: {ID: nodeID, Name: "node-a", Address: "node.example"},
		}},
	}
	got, err := projection.Projection(context.Background(), profileID)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Targets) != 2 {
		t.Fatalf("targets=%d want 2: %#v", len(got.Targets), got.Targets)
	}
	if got.RealityDest != "cdn.example:443" || len(got.RealityServerNames) != 1 || got.RealityServerNames[0] != "sni.example" {
		t.Fatalf("reality settings=%#v", got)
	}
	if got.Targets[0].HostID == nil || *got.Targets[0].HostID != hostB || got.Targets[0].Endpoint != "front.example" || got.Targets[0].Port != 443 || got.Targets[0].SNI == nil || *got.Targets[0].SNI != "front.sni" {
		t.Fatalf("front target=%#v", got.Targets[0])
	}
	if got.Targets[1].HostID == nil || *got.Targets[1].HostID != hostA || got.Targets[1].Endpoint != "node.example" || got.Targets[1].Port != publicPort || got.Targets[1].SNI == nil || *got.Targets[1].SNI != "sni.example" {
		t.Fatalf("fallback target=%#v", got.Targets[1])
	}
	serialized, err := json.Marshal(got)
	if err != nil || string(serialized) == "" || string(serialized) == "sentinel-secret" || containsBytes(serialized, "sentinel-secret") {
		t.Fatalf("secret leaked in projection: %s", serialized)
	}
}

func TestProfileConnectProjectionDefaultTargetAndMissingProfile(t *testing.T) {
	profileID, bindingID, nodeID := uuid.New(), uuid.New(), uuid.New()
	p := &profileConnectProjection{
		profiles: projectionProfiles{rows: []catalog.Profile{{ID: profileID, Protocol: "shadowsocks"}}},
		bindings: projectionBindings{rows: []bindings.Row{{ID: bindingID, ProfileID: profileID, NodeID: nodeID, Port: 8388, Enabled: true}}},
		hosts:    projectionHosts{},
		nodes:    projectionNodes{rows: map[uuid.UUID]fleet.NodeRow{nodeID: {ID: nodeID, Name: "node", Address: "198.51.100.10"}}},
	}
	got, err := p.Projection(context.Background(), profileID)
	if err != nil || len(got.Targets) != 1 {
		t.Fatalf("projection=%#v err=%v", got, err)
	}
	if got.Targets[0].HostID != nil || got.Targets[0].HostRemark != "Default" || got.Targets[0].Endpoint != "198.51.100.10" || got.Targets[0].Port != 8388 {
		t.Fatalf("default target=%#v", got.Targets[0])
	}
	missing := *p
	missing.profiles = projectionProfiles{}
	if _, err := missing.Projection(context.Background(), uuid.New()); err != ErrProfileConnectNotFound {
		t.Fatalf("missing error=%v", err)
	}
}

func TestProfileConnectProjectionEqualHostKeysAndAddressFallback(t *testing.T) {
	profileID, bindingID, nodeID := uuid.New(), uuid.New(), uuid.New()
	first, second := uuid.MustParse("00000000-0000-4000-8000-000000000001"), uuid.MustParse("00000000-0000-4000-8000-000000000002")
	at := time.Date(2026, 12, 12, 12, 0, 0, 0, time.UTC)
	p := &profileConnectProjection{
		profiles: projectionProfiles{rows: []catalog.Profile{{ID: profileID, Protocol: "shadowsocks"}}},
		bindings: projectionBindings{rows: []bindings.Row{{ID: bindingID, ProfileID: profileID, NodeID: nodeID, Port: 443, Enabled: true}}},
		hosts: projectionHosts{rows: []catalog.Host{
			{ID: second, BindingID: bindingID, Priority: 0, CreatedAt: at, Enabled: true, Remark: "second"},
			{ID: first, BindingID: bindingID, Priority: 0, CreatedAt: at, Enabled: true, Remark: "first"},
		}},
		nodes: projectionNodes{rows: map[uuid.UUID]fleet.NodeRow{nodeID: {ID: nodeID, Name: "node", Address: "[2001:db8::1]:443"}}},
	}
	got, err := p.Projection(context.Background(), profileID)
	if err != nil || len(got.Targets) != 2 {
		t.Fatalf("projection=%#v err=%v", got, err)
	}
	if got.Targets[0].HostID == nil || *got.Targets[0].HostID != first || got.Targets[1].HostID == nil || *got.Targets[1].HostID != second {
		t.Fatalf("equal-key order=%#v", got.Targets)
	}
	if got.Targets[0].Endpoint != "[2001:db8::1]" || got.Targets[0].SNI != nil {
		t.Fatalf("address/protocol fallback=%#v", got.Targets[0])
	}
}

func TestHostFromAddress(t *testing.T) {
	for _, tc := range []struct{ in, want string }{
		{"example.test:443", "example.test"},
		{"example.test", "example.test"},
		{"[2001:db8::1]:443", "[2001:db8::1]"},
		{"2001:db8::1", "2001:db8::1"},
	} {
		if got := hostFromAddress(tc.in); got != tc.want {
			t.Errorf("hostFromAddress(%q)=%q want %q", tc.in, got, tc.want)
		}
	}
}

func TestRealitySettingsReadFieldsIndependently(t *testing.T) {
	names, dest := realitySettings([]byte(`{"realityServerNames":["sni.example"],"realityDest":123}`))
	if len(names) != 1 || names[0] != "sni.example" || dest != "" {
		t.Fatalf("wrong dest type changed names: names=%v dest=%q", names, dest)
	}
	names, dest = realitySettings([]byte(`{"realityServerNames":"bad","realityDest":"cdn.example:443"}`))
	if len(names) != 0 || dest != "cdn.example:443" {
		t.Fatalf("wrong names type changed dest: names=%v dest=%q", names, dest)
	}
}

func TestRealityDestOnlyProjectsForXray(t *testing.T) {
	profileID, bindingID, nodeID := uuid.New(), uuid.New(), uuid.New()
	base := func(protocol string) *profileConnectProjection {
		return &profileConnectProjection{
			profiles: projectionProfiles{rows: []catalog.Profile{{ID: profileID, Protocol: protocol, Config: json.RawMessage(`{"realityDest":"cdn.example:443"}`)}}},
			bindings: projectionBindings{rows: []bindings.Row{{ID: bindingID, ProfileID: profileID, NodeID: nodeID, Port: 443, Enabled: true}}},
			hosts:    projectionHosts{},
			nodes:    projectionNodes{rows: map[uuid.UUID]fleet.NodeRow{nodeID: {ID: nodeID, Name: "node", Address: "node.example"}}},
		}
	}
	if got, err := base("shadowsocks").Projection(context.Background(), profileID); err != nil || got.RealityDest != "" {
		t.Fatalf("non-xray dest=%q err=%v", got.RealityDest, err)
	}
	if got, err := base("xray").Projection(context.Background(), profileID); err != nil || got.RealityDest != "cdn.example:443" {
		t.Fatalf("xray dest=%q err=%v", got.RealityDest, err)
	}
	names, _ := realitySettings([]byte(`{"realityServerNames":["good",123],"realityDest":"cdn.example:443"}`))
	if names != nil {
		t.Fatalf("partial server names survived invalid array: %v", names)
	}
}

func stringPtr(v string) *string { return &v }
func int32Ptr(v int32) *int32    { return &v }

func containsBytes(b []byte, needle string) bool {
	for i := 0; i+len(needle) <= len(b); i++ {
		if string(b[i:i+len(needle)]) == needle {
			return true
		}
	}
	return false
}
