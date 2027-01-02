package cascadeconfig

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/chainconfig"
)

// testdata/vectors.jsonl is every call the old xray cascade builders made while their
// own tests ran (parity/golden/record.ps1 -Set cascade): the input and what came out.
// A Map was written as {$map: [[key, value]]} and a Set as {$set: [...]}.
type vector struct {
	Fn     string          `json:"fn"`
	File   string          `json:"file"`
	Test   string          `json:"test"`
	Input  json.RawMessage `json:"input"`
	Output json.RawMessage `json:"output"`
}

func vectors(t *testing.T) []vector {
	t.Helper()
	f, err := os.Open("testdata/vectors.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var out []vector
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 1<<20), 1<<24)
	for sc.Scan() {
		var v vector
		if err := json.Unmarshal(sc.Bytes(), &v); err != nil {
			t.Fatal(err)
		}
		out = append(out, v)
	}
	if err := sc.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

func canonical(t *testing.T, raw []byte) any {
	t.Helper()
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		t.Fatal(err)
	}
	return v
}

func diffPaths(a, b any, path string, out *[]string) {
	switch x := a.(type) {
	case map[string]any:
		y, ok := b.(map[string]any)
		if !ok {
			*out = append(*out, path)
			return
		}
		keys := map[string]bool{}
		for k := range x {
			keys[k] = true
		}
		for k := range y {
			keys[k] = true
		}
		for k := range keys {
			xv, xok := x[k]
			yv, yok := y[k]
			if xok != yok {
				*out = append(*out, path+"."+k)
				continue
			}
			diffPaths(xv, yv, path+"."+k, out)
		}
	case []any:
		y, ok := b.([]any)
		if !ok || len(x) != len(y) {
			*out = append(*out, path)
			return
		}
		for i := range x {
			diffPaths(x[i], y[i], fmt.Sprintf("%s[%d]", path, i), out)
		}
	default:
		if !reflect.DeepEqual(a, b) {
			*out = append(*out, path)
		}
	}
}

type mapped struct {
	Map [][2]json.RawMessage `json:"$map"`
}

type recordedTopology struct {
	Positions  []Position `json:"positions"`
	Directions []struct {
		Tag      int             `json:"tag"`
		NodeIDs  []string        `json:"nodeIds"`
		Outbound json.RawMessage `json:"outbound"`
	} `json:"directions"`
	Links              []Link   `json:"links"`
	Hosts              mapped   `json:"hosts"`
	Policies           []Policy `json:"policies"`
	Auto               bool     `json:"auto"`
	ChainSocksPassword *string  `json:"chainSocksPassword"`
	EntryUserGate      *mapped  `json:"entryUserGate"`
}

func gateOf(t *testing.T, m mapped) map[string]map[int]bool {
	t.Helper()
	out := map[string]map[int]bool{}
	for _, kv := range m.Map {
		var user string
		var tags struct {
			Set []int `json:"$set"`
		}
		if json.Unmarshal(kv[0], &user) != nil || json.Unmarshal(kv[1], &tags) != nil {
			t.Fatal("entry gate: not a map of sets")
		}
		out[user] = map[int]bool{}
		for _, x := range tags.Set {
			out[user][x] = true
		}
	}
	return out
}

func topologyOf(t *testing.T, raw json.RawMessage) Topology {
	t.Helper()
	var r recordedTopology
	if err := json.Unmarshal(raw, &r); err != nil {
		t.Fatal(err)
	}
	in := Topology{Positions: r.Positions, Links: r.Links, Policies: r.Policies, Auto: r.Auto, ChainSocksPassword: r.ChainSocksPassword, Hosts: map[string]string{}}
	for _, d := range r.Directions {
		in.Directions = append(in.Directions, Direction{Tag: d.Tag, NodeIDs: d.NodeIDs, Outbound: len(d.Outbound) > 0 && string(d.Outbound) != "null"})
	}
	for _, kv := range r.Hosts.Map {
		var k, v string
		if json.Unmarshal(kv[0], &k) != nil || json.Unmarshal(kv[1], &v) != nil {
			t.Fatal("hosts: not a map of strings")
		}
		in.Hosts[k] = v
	}
	if r.EntryUserGate != nil {
		in.EntryUserGate = gateOf(t, *r.EntryUserGate)
	}
	return in
}

func decode[T any](t *testing.T, raw json.RawMessage) T {
	t.Helper()
	var v T
	if len(raw) > 0 && string(raw) != "null" {
		if err := json.Unmarshal(raw, &v); err != nil {
			t.Fatal(err)
		}
	}
	return v
}

// A cascade test can call a chain builder as part of the same scenario.
// Replay it with the input from this recording, even if another suite also called it.
func call(t *testing.T, v vector) (any, error) {
	t.Helper()
	switch v.Fn {
	case "renderChainConfig":
		return chainconfig.Render(decode[chainconfig.Input](t, v.Input))
	case "chainPoliciesOf":
		policies, refs := chainconfig.PoliciesOf(decode[[]chainconfig.RoutePolicy](t, v.Input))
		return map[string]any{"policies": policies, "ruleSets": refs}, nil
	}
	var args []json.RawMessage
	if err := json.Unmarshal(v.Input, &args); err != nil {
		t.Fatal(err)
	}
	arg := func(i int) json.RawMessage {
		if i < len(args) {
			return args[i]
		}
		return nil
	}
	switch v.Fn {
	case "buildTopologyFragmentsForNode":
		hop, err := TopologyFragments(decode[string](t, arg(0)), topologyOf(t, arg(1)))
		if hop == nil {
			return nil, err
		}
		return hop, err
	case "buildCascadeConfigs":
		return ChainConfigs(decode[[]HopInput](t, arg(0)), decode[[]chainconfig.LinkCred](t, arg(1)), decode[[]Policy](t, arg(2)))
	case "buildBalancerCascadeConfigs":
		return BalancerConfigs(decode[HopInput](t, arg(0)), decode[[]HopInput](t, arg(1)), decode[[]chainconfig.LinkCred](t, arg(2)), decode[[]Policy](t, arg(3)))
	case "applyEntryUserGate":
		return ApplyEntryUserGate(decode[[]Obj](t, arg(0)), gateOf(t, decode[mapped](t, arg(1)))), nil
	case "policyCascadeOutTag":
		tag, ok := PolicyOutTag(decode[int](t, arg(0)), Drawing(decode[string](t, arg(1))))
		if !ok {
			return nil, nil
		}
		return tag, nil
	}
	t.Fatalf("unknown recorded function %s", v.Fn)
	return nil, nil
}

func TestEveryCallOfTheOldBuildersBuildsTheSame(t *testing.T) {
	counts := map[string]int{}
	for _, v := range vectors(t) {
		got, err := call(t, v)
		want := canonical(t, v.Output)
		if m, isMap := want.(map[string]any); isMap && m["throw"] != nil {
			thrown := m["throw"]
			if err == nil {
				t.Errorf("%s %q: the old code threw %v, Go did not", v.File, v.Test, thrown)
				continue
			}
			counts[v.Fn]++
			continue
		}
		if err != nil {
			t.Errorf("%s %q: %v", v.File, v.Test, err)
			continue
		}
		blob, err := json.Marshal(got)
		if err != nil {
			t.Fatal(err)
		}
		var paths []string
		diffPaths(want, canonical(t, blob), v.Fn, &paths)
		if len(paths) > 0 {
			sort.Strings(paths)
			t.Errorf("%s %q differs: %s", v.File, v.Test, strings.Join(paths, " "))
			continue
		}
		counts[v.Fn]++
	}
	wantCounts := map[string]int{
		"buildTopologyFragmentsForNode": 48, "buildCascadeConfigs": 18, "buildBalancerCascadeConfigs": 5,
		"applyEntryUserGate": 4, "policyCascadeOutTag": 14, "renderChainConfig": 22, "chainPoliciesOf": 1,
	}
	if !reflect.DeepEqual(counts, wantCounts) {
		t.Errorf("compared recordings: %v, want %v", counts, wantCounts)
	}
	t.Logf("compared recordings: %v", counts)
}

// Four dial-family recordings exercise distinct source/destination combinations.
// Checking their identities catches one being replaced by a duplicate in the corpus.
func TestRecordedChainLegDialFamilies(t *testing.T) {
	type leg struct{ from, destinations string }
	named := "next.example.com,next.example.com"
	want := map[leg]int{
		{"10.0.0.1", named}:               1,
		{"10.0.0.1", "10.0.1.1,10.0.1.2"}: 1,
		{"transit.example.com", named}:    1,
		{"", named}:                       1,
	}
	got := map[leg]int{}
	for _, v := range vectors(t) {
		if v.Fn != "renderChainConfig" || v.File != "chain.dial-family.test.ts" || !strings.HasPrefix(v.Test, "the chain leg > ") {
			continue
		}
		input := decode[chainconfig.Input](t, v.Input)
		var destinations []string
		for _, out := range input.Out {
			destinations = append(destinations, out.Host)
		}
		got[leg{input.SelfHost, strings.Join(destinations, ",")}]++
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("dial-family recordings: %v, want %v", got, want)
	}
}

// The archived Fastify xray goldens (cascades/__testdata__/xray-*.json) are outputs
// the vectors hold.
func TestTheVectorsHoldTheXrayGoldens(t *testing.T) {
	dir := filepath.Join("..", "testdata", "legacy-cascades", "__testdata__")
	files, err := filepath.Glob(filepath.Join(dir, "xray-*.json"))
	if err != nil || len(files) == 0 {
		t.Fatalf("no xray goldens: %v", err)
	}
	vs := vectors(t)
	for _, f := range files {
		raw, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		golden := canonical(t, raw)
		found := false
		for _, v := range vs {
			if v.Fn == "buildTopologyFragmentsForNode" && reflect.DeepEqual(canonical(t, v.Output), golden) {
				found = true
			}
		}
		if !found {
			t.Errorf("%s: no recorded call built it", filepath.Base(f))
		}
	}
	t.Logf("xray goldens held by the vectors: %d", len(files))
}
