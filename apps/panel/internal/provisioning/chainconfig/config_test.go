package chainconfig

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
)

// testdata/vectors.jsonl is every call the old renderers made while their own tests
// ran (chain.config, chain.exit-policy, chain.foreign, chain.legs and chain.tunnel
// tests, taken with parity/golden/record.ps1): the input and what came out. The
// goldens of cascades/__testdata__ are among the outputs, and the test checks that.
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

// canonical is the value as canonicalJson compares it: parsed, numbers as float64.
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

func TestEveryCallOfTheOldRenderersRendersTheSame(t *testing.T) {
	counts := map[string]int{}
	for _, v := range vectors(t) {
		switch v.Fn {
		case "renderChainConfig":
			var in Input
			if err := json.Unmarshal(v.Input, &in); err != nil {
				t.Fatal(err)
			}
			got, err := Render(in)
			if err != nil {
				t.Errorf("%s %q: %v", v.File, v.Test, err)
				continue
			}
			blob, err := json.Marshal(got)
			if err != nil {
				t.Fatal(err)
			}
			var paths []string
			diffPaths(canonical(t, v.Output), canonical(t, blob), "config", &paths)
			if len(paths) > 0 {
				sort.Strings(paths)
				t.Errorf("%s %q differs: %s", v.File, v.Test, strings.Join(paths, " "))
				continue
			}
		case "renderTunnelConf":
			var args []json.RawMessage
			if err := json.Unmarshal(v.Input, &args); err != nil {
				t.Fatal(err)
			}
			var tun Tunnel
			var end, peer string
			if err := json.Unmarshal(args[0], &tun); err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal(args[1], &end); err != nil {
				t.Fatal(err)
			}
			if len(args) > 2 {
				_ = json.Unmarshal(args[2], &peer) // null or absent is no host
			}
			got, err := TunnelConf(tun, end, peer)
			if err != nil {
				t.Fatal(err)
			}
			var want string
			if err := json.Unmarshal(v.Output, &want); err != nil {
				t.Fatal(err)
			}
			if got != want {
				t.Errorf("%s %q: tunnel conf differs:\n%s\nwant\n%s", v.File, v.Test, got, want)
				continue
			}
		case "chainPoliciesOf", "chainNodePolicyOf":
			got, err := policyCall(v.Fn, v.Input)
			if err != nil {
				t.Fatal(err)
			}
			want := canonical(t, v.Output)
			var paths []string
			diffPaths(want, canonical(t, got), v.Fn, &paths)
			if len(paths) > 0 {
				sort.Strings(paths)
				t.Errorf("%s %q differs: %s", v.File, v.Test, strings.Join(paths, " "))
				continue
			}
		default:
			t.Fatalf("unknown recorded function %s", v.Fn)
		}
		counts[v.Fn]++
	}
	wantCounts := map[string]int{"renderChainConfig": 44, "renderTunnelConf": 7, "chainNodePolicyOf": 5, "chainPoliciesOf": 2}
	if !reflect.DeepEqual(counts, wantCounts) {
		t.Errorf("compared recordings: %v, want %v", counts, wantCounts)
	}
	t.Logf("compared recordings: %v", counts)
}

// The archived Fastify goldens (cascades/__testdata__) are outputs the vectors
// hold, so a vector set taken without them fails here.
func TestTheVectorsHoldEveryGolden(t *testing.T) {
	dir := filepath.Join("..", "testdata", "legacy-cascades", "__testdata__")
	files, err := filepath.Glob(filepath.Join(dir, "chain*.json"))
	if err != nil {
		t.Fatal(err)
	}
	confs, _ := filepath.Glob(filepath.Join(dir, "tunnel8-*.conf"))
	vs := vectors(t)
	held := 0
	for _, f := range append(files, confs...) {
		// Not a renderer's output: the cell, port and transports of three leg
		// credentials, read off shared constants (chain.legs.test.ts:149-162).
		if filepath.Base(f) == "chain5-legs.json" {
			continue
		}
		held++
		raw, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		found := false
		for _, v := range vs {
			if strings.HasSuffix(f, ".conf") {
				var s string
				if v.Fn == "renderTunnelConf" && json.Unmarshal(v.Output, &s) == nil && s == strings.ReplaceAll(string(raw), "\r\n", "\n") {
					found = true
				}
				continue
			}
			if v.Fn == "renderChainConfig" && reflect.DeepEqual(canonical(t, v.Output), canonical(t, raw)) {
				found = true
			}
		}
		if !found {
			t.Errorf("%s: no recorded call rendered it", filepath.Base(f))
		}
	}
	t.Logf("goldens held by the vectors: %d of %d (chain5-legs.json is not a render)", held, len(files)+len(confs))
}

// policyCall runs the Go translation of a recorded chain-policy call and writes its
// answer in the old shape.
func policyCall(fn string, input json.RawMessage) ([]byte, error) {
	if fn == "chainPoliciesOf" {
		var in []RoutePolicy
		if err := json.Unmarshal(input, &in); err != nil {
			return nil, err
		}
		policies, refs := PoliciesOf(in)
		return json.Marshal(map[string]any{"policies": policies, "ruleSets": refs})
	}
	var in []struct {
		Match struct {
			Domain   []string `json:"domain"`
			IP       []string `json:"ip"`
			Port     string   `json:"port"`
			Protocol []string `json:"protocol"`
			Network  string   `json:"network"`
		} `json:"match"`
		Action struct {
			Kind string `json:"kind"`
		} `json:"action"`
	}
	if err := json.Unmarshal(input, &in); err != nil {
		return nil, err
	}
	var rules []NodePolicyRule
	for _, r := range in {
		rules = append(rules, NodePolicyRule{Domain: r.Match.Domain, IP: r.Match.IP, Port: r.Match.Port, Protocol: r.Match.Protocol, Network: r.Match.Network, Action: r.Action.Kind})
	}
	out, refs, warp := NodePolicyOf(rules)
	if out == nil {
		out = []map[string]any{}
	}
	return json.Marshal(map[string]any{"rules": out, "ruleSets": refs, "usesWarp": warp})
}
