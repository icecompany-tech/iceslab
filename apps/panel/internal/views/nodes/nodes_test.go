package nodes

import (
	"encoding/json"
	"net/url"
	"reflect"
	"testing"

	"github.com/google/uuid"

	catalog "github.com/icecompany-tech/iceslab/apps/panel/internal/catalog/contract"
	fleet "github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/contract"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/httpjson"
	topology "github.com/icecompany-tech/iceslab/apps/panel/internal/topology/contract"
)

func s(v string) *string { return &v }

func TestNodeListQuery(t *testing.T) {
	for _, tc := range []struct {
		query  string
		page   int64
		limit  int
		status *string
	}{
		{"status=", 1, 50, nil},
		{"status=%20", 1, 50, s(" ")},
		{"status=online;", 1, 50, s("online;")},
		{"status=%ZZ", 1, 50, s("%ZZ")},
		{"status=online&page=4294967297&limit=1", 4294967297, 1, s("online")},
	} {
		values := httpjson.ParseQuery(tc.query)
		got, refusal := readFilter(values)
		if refusal != nil || got.Page != tc.page || got.Limit != tc.limit || !reflect.DeepEqual(got.Status, tc.status) {
			t.Errorf("query %q: filter %+v, refusal %v", tc.query, got, refusal)
		}
	}
}

// Fastify preserves repeated keys as arrays before Zod coerces numbers or reads strings.
func TestNodeListRejectsRepeatedParameters(t *testing.T) {
	q := url.Values{
		"page": {"1", "2"}, "limit": {"5", "5"},
		"status": {"online", "offline"}, "regionId": {"a", "b"},
	}
	_, refusal := readFilter(q)
	if refusal == nil {
		t.Fatal("repeated keys were accepted")
	}
	issues := refusal.Fields["issues"].([]any)
	fields := []string{"page", "limit", "status", "regionId"}
	if len(issues) != len(fields) {
		t.Fatalf("issues: %v", issues)
	}
	for i, name := range fields {
		issue := issues[i].(map[string]any)
		message := "Invalid input: expected number, received NaN"
		if name == "status" || name == "regionId" {
			message = "Invalid input: expected string, received array"
		}
		if !reflect.DeepEqual(issue["path"], []string{name}) || issue["code"] != "invalid_type" || issue["message"] != message {
			t.Errorf("%s: %v", name, issue)
		}
	}
}

// Two native hysteria bindings fill one slot: the node serves the last by port. A
// lone mieru is no gap, two are shared users; mtproto is a shared secret always.
func TestSlotsAndScopeGaps(t *testing.T) {
	a, b, m1, m2, mt := uuid.New(), uuid.New(), uuid.New(), uuid.New(), uuid.New()
	bindings := []catalog.PushedBinding{
		{ID: a, Port: 443, ProfileName: "hy-a", Protocol: "hysteria"},
		{ID: m1, Port: 500, ProfileName: "mi-1", Protocol: "mieru"},
		{ID: b, Port: 8443, ProfileName: "hy-b", Protocol: "hysteria"},
		{ID: m2, Port: 600, ProfileName: "mi-2", Protocol: "mieru"},
		{ID: mt, Port: 700, ProfileName: "mt", Protocol: "mtproto"},
		{ID: uuid.New(), Port: 800, ProfileName: "hy-sb", Protocol: "hysteria", Engine: s("singbox")},
	}
	c := slotConflicts(bindings)
	if len(c) != 1 || c[0].Engine != "hysteria" || c[0].ServedBindingID != b || len(c[0].Bindings) != 2 {
		t.Fatalf("conflicts %+v", c)
	}
	g := scopeGaps(bindings)
	if len(g) != 3 || g[0].Gap != "shared-users" || g[2].Gap != "shared-secret" {
		t.Fatalf("gaps %+v", g)
	}
}

func TestTheAgentPortIsTheAddresses(t *testing.T) {
	for addr, want := range map[string]string{"n.example": "1337", "n.example:2222": "2222", "n.example:": "1337", "n.example:x": "1337"} {
		if got := agentPort(addr); got != want {
			t.Errorf("%s: %s", addr, got)
		}
	}
}

// A row before the column: the label's core and sing-box, in ENGINE_NAMES order.
func TestIntendedEnginesOfAnOldRow(t *testing.T) {
	got := intendedEngines(fleet.NodeRow{Protocol: "tuic", SingboxEngine: true})
	if len(got) != 1 || got[0] != "singbox" {
		t.Fatalf("got %v", got)
	}
	got = intendedEngines(fleet.NodeRow{IntendedEngines: []string{"singbox", "xray", "bogus"}})
	if len(got) != 2 || got[0] != "xray" {
		t.Fatalf("got %v", got)
	}
}

// neededBy only on rows that name their engine; the generation off the installed
// amneziawg row.
func TestCoresCarryNeededBy(t *testing.T) {
	stored := []byte(`{"cores":[{"name":"xray","engine":"xray"},{"name":"amneziawg","engine":"amneziawg","installed":true,"awgProtocol":3},{"name":"old"}]}`)
	cores := coresWithNeededBy(stored, map[string]int{"xray|xray": 2}).(map[string]any)["cores"].([]any)
	if cores[0].(map[string]any)["neededBy"] != 2 || cores[1].(map[string]any)["neededBy"] != 0 {
		t.Fatalf("got %v", cores)
	}
	if _, has := cores[2].(map[string]any)["neededBy"]; has {
		t.Fatal("a row without an engine got a count")
	}
	if g := awgProtocol(stored); g == nil || *g != 3 {
		t.Fatalf("awg %v", g)
	}
}

// The agent's report: its exits put back on the policy's cascade rules by either
// drawing's name, a rule no exit names left out, and an exit no rule names kept
// with no rule (node-policies.service.ts:303-341).
func TestTheAgentReportNamesTheRulesBehindEachExit(t *testing.T) {
	tag := func(n int32) *int32 { return &n }
	legacy, handover, other := uuid.New(), uuid.New(), uuid.New()
	rules := []topology.CascadeRule{{ID: legacy, DirectionTag: tag(4)}, {ID: handover, DirectionTag: tag(4)}, {ID: other, DirectionTag: tag(5)}, {ID: uuid.New()}}
	var stored map[string]any
	if err := json.Unmarshal([]byte(`{"drawing":"handover","notDrawn":[{"exit":"cascade-link-out-chain-d4","direction":4},{"exit":"cascade-link-out-d9-0","direction":9}],"renderedAt":"2026-11-01T00:00:00Z"}`), &stored); err != nil {
		t.Fatal(err)
	}
	blob, err := json.Marshal(reportOf(stored, rules))
	if err != nil {
		t.Fatal(err)
	}
	want := `{"drawing":"handover","notDrawn":[{"direction":4,"exit":"cascade-link-out-chain-d4","ruleIds":["` + legacy.String() + `","` + handover.String() + `"]},{"direction":9,"exit":"cascade-link-out-d9-0","ruleIds":[]}],"renderedAt":"2026-11-01T00:00:00Z"}`
	if string(blob) != want {
		t.Fatalf("got\n%s\nwant\n%s", blob, want)
	}
}

func TestOperatorGREMultiProtocolCapability(t *testing.T) {
	for _, tc := range []struct {
		name, fields string
		want         bool
	}{
		{"both", `,"greRenewalV1":true,"greMultiProtocolV1":true`, true},
		{"old", `,"greRenewalV1":true`, false},
		{"no renewal", `,"greMultiProtocolV1":true`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			data := []byte(`{"greTunnelV1":true,"greApplyV1":true,"chainEngine":"singbox","cores":[{"name":"singbox","engine":"singbox"}]` + tc.fields + `}`)
			cores := coresWithNeededBy(data, nil).(map[string]any)
			if (cores["greMultiProtocolV1"] == true) != tc.want {
				t.Fatal("operator cores misreported GRE multiprotocol")
			}
		})
	}
}
