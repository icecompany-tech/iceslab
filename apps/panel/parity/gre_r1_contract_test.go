package parity_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/topology/cascades/input"
)

// GRE-R1 exercises the operator-facing Go input contract on the current
// working slice. It preserves direct/AWG and includes GRE in the same complete
// 2/3/5-node matrix. This is parser/API coverage only, not tunnel forwarding.
func TestGREP1APIUnderlayMatrixBaseline(t *testing.T) {
	for _, nodeCount := range []int{2, 3, 5} {
		for _, underlay := range []string{"direct", "awg", "gre"} {
			t.Run(fmt.Sprintf("create/%dnodes/%s", nodeCount, underlay), func(t *testing.T) {
				body := greR1CascadeBody(t, nodeCount, underlay)
				got, err := input.Parse(body)
				if err != nil {
					t.Fatalf("legacy %s create rejected: %v", underlay, err)
				}
				assertGREP1Shape(t, got.Positions, nodeCount, underlay)
			})
			t.Run(fmt.Sprintf("update/%dnodes/%s", nodeCount, underlay), func(t *testing.T) {
				body := greR1CascadeBody(t, nodeCount, underlay)
				got, err := input.ParseUpdate(body)
				if err != nil {
					t.Fatalf("legacy %s update rejected: %v", underlay, err)
				}
				assertGREP1Shape(t, got.Positions, nodeCount, underlay)
				if !got.PositionsSet || !got.DirectionsSet {
					t.Fatal("update did not retain positions/directions presence")
				}
			})
		}
	}
}

func TestGREP1LegacyUnknownUnderlayIsRefusedBeforeWrite(t *testing.T) {
	for _, underlay := range []string{"wireguard", ""} {
		t.Run(fmt.Sprintf("%q", underlay), func(t *testing.T) {
			body := greR1CascadeBody(t, 2, underlay)
			_, err := input.Parse(body)
			if err == nil {
				t.Fatalf("unsupported underlay %q was accepted", underlay)
			}
			var validation *input.ValidationError
			if !errors.As(err, &validation) {
				t.Fatalf("error type = %T, want *input.ValidationError", err)
			}
			if !hasGREP1Issue(validation, "linkParams", "underlay") {
				t.Fatalf("underlay refusal did not identify the linkParams.underlay field: %+v", validation.Issues)
			}
		})
	}
}

// greR1Tunnel is the agreed node-side wire shape. It lives in this parity
// package until PANEL/NODE publish the shared contract; keeping the oracle here
// prevents the test from silently extending the legacy input validator.
type greR1Tunnel struct {
	LinkID         string `json:"linkId"`
	Revision       int64  `json:"revision"`
	Iface          string `json:"iface"`
	LocalOuter     string `json:"localOuter"`
	RemoteOuter    string `json:"remoteOuter"`
	LocalInnerCIDR string `json:"localInnerCidr"`
	RemoteInner    string `json:"remoteInner"`
	MTU            int    `json:"mtu"`
}

const greR1DefaultMTU = 1400

type greR1NodeView struct {
	Cores greR1NodeCores `json:"cores"`
}

type greR1NodeCores struct {
	GRETunnelV1 bool `json:"greTunnelV1"`
}

func TestGREP1TunnelDTOAndCapabilityGate(t *testing.T) {
	valid := greR1Tunnel{
		LinkID: "gre-link-1", Revision: 7, Iface: "gre-r1-1",
		LocalOuter: "198.51.100.10", RemoteOuter: "198.51.100.11",
		LocalInnerCIDR: "10.255.1.1/30", RemoteInner: "10.255.1.2/30", MTU: greR1DefaultMTU,
	}
	right := valid
	right.LocalOuter, right.RemoteOuter = valid.RemoteOuter, valid.LocalOuter
	right.LocalInnerCIDR, right.RemoteInner = valid.RemoteInner, valid.LocalInnerCIDR
	if err := validateGREP1TunnelPair(valid, right); err != nil {
		t.Fatalf("valid DTO rejected: %v", err)
	}
	for _, mtu := range []int{1279, 1477} {
		bad := valid
		bad.MTU = mtu
		if err := validateGREP1TunnelPair(bad, right); err == nil {
			t.Fatalf("accepted out-of-range MTU %d", mtu)
		}
	}
	for name, mutate := range map[string]func(*greR1Tunnel, *greR1Tunnel){
		"link id mismatch":             func(a, _ *greR1Tunnel) { a.LinkID = "other" },
		"revision mismatch":            func(a, _ *greR1Tunnel) { a.Revision++ },
		"outer addresses not mirrored": func(a, _ *greR1Tunnel) { a.RemoteOuter = "198.51.100.99" },
		"inner addresses not mirrored": func(a, _ *greR1Tunnel) { a.RemoteInner = "10.255.1.6/30" },
	} {
		t.Run(name, func(t *testing.T) {
			left, pairRight := valid, right
			mutate(&left, &pairRight)
			if err := validateGREP1TunnelPair(left, pairRight); err == nil {
				t.Fatal("accepted an asymmetric pair")
			}
		})
	}
	if err := validateGREP1TunnelPair(valid, right); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name        string
		left, right bool
	}{
		{"left lacks greTunnelV1", false, true},
		{"right lacks greTunnelV1", true, false},
	} {
		if tc.left && tc.right {
			t.Fatalf("invalid capability case %q", tc.name)
		}
		if greR1CapabilityReady(tc.left, tc.right) {
			t.Fatalf("capability gate opened for %q", tc.name)
		}
	}
	if !greR1CapabilityReady(true, true) {
		t.Fatal("capability gate did not open when both ends advertise greTunnelV1")
	}
	leftNode := greR1NodeView{Cores: greR1NodeCores{GRETunnelV1: true}}
	rightNode := greR1NodeView{Cores: greR1NodeCores{GRETunnelV1: true}}
	if !greR1CapabilityReadyFromNodeViews(leftNode, rightNode) {
		t.Fatal("cores.greTunnelV1 was not recognized on both node views")
	}
	rightNode.Cores.GRETunnelV1 = false
	if greR1CapabilityReadyFromNodeViews(leftNode, rightNode) {
		t.Fatal("capability gate ignored missing cores.greTunnelV1")
	}
	encoded := greMustJSON(t, leftNode)
	if !strings.Contains(string(encoded), `"cores":{"greTunnelV1":true}`) {
		t.Fatalf("node capability DTO omitted cores.greTunnelV1: %s", encoded)
	}
	if greR1RevisionReady(7, 8) || !greR1RevisionReady(8, 7) {
		t.Fatal("revision gate did not reject stale or accept newer revision")
	}
	if got := greR1ApplyStatus(true, true); got != 409 {
		t.Fatalf("supporting pair returned apply status %d, want temporary 409", got)
	}
	if got := greR1ApplyStatus(true, false); got != 409 {
		t.Fatalf("unsupported pair returned apply status %d, want 409", got)
	}
}

func validateGREP1TunnelPair(left, right greR1Tunnel) error {
	if left.MTU < 1280 || left.MTU > 1476 || right.MTU < 1280 || right.MTU > 1476 {
		return fmt.Errorf("mtu outside 1280..1476")
	}
	if left.LinkID == "" || left.LinkID != right.LinkID || left.Revision <= 0 || left.Revision != right.Revision {
		return fmt.Errorf("link identity or revision is not shared")
	}
	if left.LocalOuter != right.RemoteOuter || left.RemoteOuter != right.LocalOuter {
		return fmt.Errorf("outer addresses are not mirrored")
	}
	if left.LocalInnerCIDR != right.RemoteInner || left.RemoteInner != right.LocalInnerCIDR {
		return fmt.Errorf("inner CIDRs are not mirrored")
	}
	return nil
}

func greR1CapabilityReady(left, right bool) bool { return left && right }

func greR1CapabilityReadyFromNodeViews(left, right greR1NodeView) bool {
	return greR1CapabilityReady(left.Cores.GRETunnelV1, right.Cores.GRETunnelV1)
}

func greR1RevisionReady(candidate, applied int64) bool { return candidate > applied }

// greR1ApplyStatus deliberately remains a refusal until PANEL/BACK implement
// the actual GRE state transition. Support discovery is separate from apply.
func greR1ApplyStatus(left, right bool) int {
	_ = greR1CapabilityReady(left, right)
	return 409
}

func greR1CascadeBody(t *testing.T, nodeCount int, underlay string) []byte {
	t.Helper()
	if nodeCount < 2 || nodeCount > 5 {
		t.Fatalf("invalid synthetic node count %d", nodeCount)
	}
	nodes := make([]uuid.UUID, nodeCount)
	for i := range nodes {
		nodes[i] = uuid.New()
	}
	positions := make([]map[string]any, nodeCount-1)
	for i := range positions {
		positions[i] = map[string]any{
			"nodeIds":      []string{nodes[i].String()},
			"position":     i,
			"linkProtocol": "vless",
			"linkParams":   greR1LinkParams(underlay),
		}
		if i == 0 {
			positions[i]["entryProtocol"] = "xray"
		}
	}
	return greMustJSON(t, map[string]any{
		"name":      "gre-r1-synthetic",
		"mode":      "chain",
		"positions": positions,
		"directions": []map[string]any{{
			"nodeIds":      []string{nodes[nodeCount-1].String()},
			"linkProtocol": "vless",
			"linkParams":   greR1LinkParams(underlay),
		}},
	})
}

func assertGREP1Shape(t *testing.T, positions []input.Position, nodeCount int, wantUnderlay string) {
	t.Helper()
	if len(positions) != nodeCount-1 {
		t.Fatalf("positions=%d, want %d", len(positions), nodeCount-1)
	}
	for i, position := range positions {
		if position.LinkParams == nil || position.LinkParams.Underlay == nil || *position.LinkParams.Underlay != wantUnderlay {
			t.Fatalf("position %d lost underlay %q: %+v", i, wantUnderlay, position.LinkParams)
		}
		if wantUnderlay == "gre" && (position.LinkParams.GREMTU == nil || *position.LinkParams.GREMTU != greR1DefaultMTU) {
			t.Fatalf("position %d lost default GRE MTU: %+v", i, position.LinkParams)
		}
	}
}

func greR1LinkParams(underlay string) map[string]any {
	params := map[string]any{"underlay": underlay}
	if underlay == "gre" {
		params["greMtu"] = greR1DefaultMTU
	}
	return params
}

func hasGREP1Issue(err *input.ValidationError, path ...string) bool {
	for _, issue := range err.Issues {
		parts := make([]string, 0, len(issue.Path))
		for _, item := range issue.Path {
			parts = append(parts, fmt.Sprint(item))
		}
		if len(parts) >= len(path) && strings.Join(parts[len(parts)-len(path):], ".") == strings.Join(path, ".") {
			return true
		}
	}
	return false
}

func greMustJSON(t *testing.T, value any) []byte {
	t.Helper()
	body, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return body
}
