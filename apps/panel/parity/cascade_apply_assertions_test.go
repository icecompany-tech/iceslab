package parity_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"testing"

	wire "github.com/icecompany-tech/iceslab/packages/contract"
)

// assertCascadeApplyBody validates the rendered wire object rather than
// searching its JSON text. The role selects the production-side port shape:
// entry outbounds carry link servers, while exits carry linkIngressPort and
// their inbound port.
func assertCascadeApplyBody(body []byte, wantPort int, wantRole string) error {
	var req wire.ApplyInboundsRequest
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	if err := dec.Decode(&req); err != nil {
		return fmt.Errorf("decode apply request: %w", err)
	}
	if req.Cascade == nil {
		return fmt.Errorf("cascade fragment is absent")
	}
	var fragment map[string]any
	dec = json.NewDecoder(bytes.NewReader(req.Cascade.Fragments))
	dec.UseNumber()
	if err := dec.Decode(&fragment); err != nil {
		return fmt.Errorf("decode cascade fragment: %w", err)
	}
	if wantRole == "entry" {
		if !entryPortIsExact(fragment, wantPort) {
			return fmt.Errorf("entry cascade fragment has no exact outbound server port %d", wantPort)
		}
	} else if wantRole == "exit" {
		if !exitPortIsExact(fragment, wantPort) {
			return fmt.Errorf("exit cascade fragment has no exact ingress/inbound port %d", wantPort)
		}
	} else {
		return fmt.Errorf("unknown cascade role %q", wantRole)
	}
	return nil
}


func exactPort(v any, want int) bool {
	n, ok := v.(json.Number)
	if !ok {
		return false
	}
	got, err := n.Int64()
	return err == nil && got == int64(want)
}

func entryPortIsExact(fragment map[string]any, want int) bool {
	if _, present := fragment["linkIngressPort"]; present {
		return false
	}
	if inbounds, present := fragment["inbounds"]; present {
		if list, ok := inbounds.([]any); !ok || len(list) != 0 {
			return false
		}
	}
	outbounds, ok := fragment["outbounds"].([]any)
	if !ok || len(outbounds) == 0 {
		return false
	}
	seen := 0
	for _, raw := range outbounds {
		out, ok := raw.(map[string]any)
		if !ok {
			return false
		}
		settings, ok := out["settings"].(map[string]any)
		if !ok {
			continue
		}
		servers, ok := settings["servers"].([]any)
		if !ok {
			continue
		}
		for _, rawServer := range servers {
			server, ok := rawServer.(map[string]any)
			if !ok || !exactPort(server["port"], want) {
				return false
			}
			seen++
		}
	}
	return seen > 0
}

func exitPortIsExact(fragment map[string]any, want int) bool {
	if !exactPort(fragment["linkIngressPort"], want) {
		return false
	}
	inbounds, ok := fragment["inbounds"].([]any)
	if !ok || len(inbounds) == 0 {
		return false
	}
	seen := 0
	for _, raw := range inbounds {
		inbound, ok := raw.(map[string]any)
		if !ok || !exactPort(inbound["port"], want) {
			return false
		}
		seen++
	}
	if seen == 0 {
		return false
	}
	// Exit fragments only carry the direct freedom outbound. Any server port
	// here would be an entry-side link and must not be accepted.
	if outbounds, present := fragment["outbounds"]; present {
		list, ok := outbounds.([]any)
		if !ok {
			return false
		}
		for _, raw := range list {
			out, ok := raw.(map[string]any)
			if !ok {
				return false
			}
			if settings, ok := out["settings"].(map[string]any); ok {
				if servers, ok := settings["servers"].([]any); ok && len(servers) > 0 {
					return false
				}
			}
		}
	}
	return true
}

func TestAssertCascadeApplyBodyChecksRoleAndExactPort(t *testing.T) {
	makeEntryBody := func(port string) []byte {
		t.Helper()
		body, err := json.Marshal(wire.ApplyInboundsRequest{Cascade: &wire.NodeCascade{Engine: "xray", Fragments: json.RawMessage(fmt.Sprintf(`{"inbounds":[],"outbounds":[{"settings":{"servers":[{"port":%s}]}}]}`, port))}})
		if err != nil {
			t.Fatal(err)
		}
		return body
	}
	makeExitBody := func(linkPort, inboundPort string) []byte {
		t.Helper()
		body, err := json.Marshal(wire.ApplyInboundsRequest{Cascade: &wire.NodeCascade{Engine: "xray", Fragments: json.RawMessage(fmt.Sprintf(`{"inbounds":[{"port":%s}],"outbounds":[{"protocol":"freedom"}],"linkIngressPort":%s}`, inboundPort, linkPort))}})
		if err != nil {
			t.Fatal(err)
		}
		return body
	}
	if err := assertCascadeApplyBody(makeEntryBody("24000"), 24000, "entry"); err != nil {
		t.Fatal(err)
	}
	if err := assertCascadeApplyBody(makeEntryBody("24001"), 24000, "entry"); err == nil {
		t.Fatal("accepted wrong port")
	}
	if err := assertCascadeApplyBody(makeExitBody("24000", "24000"), 24000, "exit"); err != nil {
		t.Fatal(err)
	}
	if err := assertCascadeApplyBody(makeExitBody("24000", "24001"), 24000, "exit"); err == nil {
		t.Fatal("accepted wrong inbound port")
	}
	if err := assertCascadeApplyBody(makeExitBody("24001", "24000"), 24000, "exit"); err == nil {
		t.Fatal("accepted wrong ingress port")
	}
	if err := assertCascadeApplyBody(makeExitBody("24000", "24000"), 24000, "entry"); err == nil {
		t.Fatal("accepted exit fragment as entry")
	}
	if err := assertCascadeApplyBody(makeEntryBody("24000.5"), 24000, "entry"); err == nil {
		t.Fatal("accepted fractional port")
	}
	if err := assertCascadeApplyBody(makeEntryBody("24000e2"), 24000, "entry"); err == nil {
		t.Fatal("accepted exponent port")
	}
	postern := []byte(`{"cascade":{"engine":"xray","fragments":{"inbounds":[],"outbounds":[{"settings":{"servers":[{"port":24000},{"port":24001}]}}]}}}`)
	if err := assertCascadeApplyBody(postern, 24000, "entry"); err == nil {
		t.Fatal("accepted an unrelated outbound port")
	}
}
