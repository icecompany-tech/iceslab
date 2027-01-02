package xray

import (
	"strings"
	"testing"

	"github.com/icecompany-tech/iceslab/apps/node/internal/core"
)

func TestBindingIdentityRejectsMismatchedConfig(t *testing.T) {
	a := multiAdapter(t)
	raw := []byte(`{"security":"none","subprotocol":"vless","inboundId":"binding-b"}`)
	if err := a.ApplyIdentifiedInbound("binding-a", 28441, raw); err == nil || len(a.inbounds) != 0 {
		t.Fatal("a mismatched embedded ID was accepted")
	}
	if err := a.ApplyIdentifiedInbound("binding-a", 28441, []byte(`{"security":"none","subprotocol":"vless"}`)); err != nil {
		t.Fatal(err)
	}
	if got := a.inbounds["binding-a"]; got.ID != "binding-a" || got.ListenPort != 28441 {
		t.Fatal("the listener did not inherit the envelope ID")
	}
}

func TestFailedBindingRetirementStopsOldXrayAndRetries(t *testing.T) {
	c := &pickyCore{}
	a, _ := pickyAdapter(t, c)
	const left, right = "binding-a", "binding-b"
	for id, port := range map[string]int{left: 28441, right: 28442} {
		if err := a.ApplyIdentifiedInbound(id, port, []byte(`{"security":"none","subprotocol":"vless"}`)); err != nil {
			t.Fatal(err)
		}
	}
	if err := a.AddUserOn(core.User{UserID: "scoped", XrayUUID: "fixture"}, []string{left, right}); err != nil {
		t.Fatal(err)
	}
	if err := a.AddUser(core.User{UserID: "legacy", XrayUUID: "legacy-fixture"}); err != nil {
		t.Fatal(err)
	}
	c.mu.Lock()
	c.refuse = `"port": 28442`
	c.mu.Unlock()
	if err := a.RetainInbounds([]string{right}); err == nil || a.Healthy() {
		t.Fatal("the failed retirement left the old process serving or was acknowledged")
	}
	a.mu.Lock()
	pending, scope, legacy := a.retirementPending, a.users["scoped"].Inbounds, a.users["legacy"]
	a.mu.Unlock()
	if !pending || scope != right || legacy.ID == "" || legacy.Inbounds != "" {
		t.Fatal("retirement did not narrow only the explicit scope")
	}
	c.mu.Lock()
	c.refuse = ""
	c.mu.Unlock()
	if err := a.RetainInbounds([]string{right}); err != nil || !a.Healthy() {
		t.Fatal("an identical retirement retry failed to repair the process")
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.retirementPending || strings.Contains(a.users["scoped"].Inbounds, left) {
		t.Fatal("retry retained the retired binding")
	}
}
