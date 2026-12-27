package xray

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/netip"
	"os"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/icecompany-tech/iceslab/apps/node/internal/core"
)

const sourceTestIP = "10.77.0.11"

var sourceTestUser = core.User{
	UserID: "aaaaaaaa-1111-4000-8000-000000000001", XrayUUID: "aaaaaaaa-3333-4000-8000-000000000003",
}

func sourceTestAssigned(ip netip.Addr) bool { return ip.String() == sourceTestIP }

func applySourceTestInbounds(t *testing.T, a *Adapter) {
	t.Helper()
	for _, in := range []struct {
		id   string
		port int
	}{{"personal-in", 24441}, {"other-in", 24442}} {
		if err := a.ApplyIdentifiedInbound(in.id, in.port, []byte(`{"security":"none","subprotocol":"vless"}`)); err != nil {
			t.Fatal(err)
		}
	}
}

func readSourceConfig(t *testing.T, a *Adapter) []byte {
	t.Helper()
	b, err := os.ReadFile(a.cfg.ConfigPath)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestPersonalSourceRendersOneScopedIPv4Outbound(t *testing.T) {
	a := multiAdapter(t)
	applySourceTestInbounds(t, a)
	other := core.User{UserID: "another-user", XrayUUID: "bbbbbbbb-3333-4000-8000-000000000003"}
	if err := a.AddUserOn(other, []string{"other-in"}); err != nil {
		t.Fatal(err)
	}
	if err := a.ApplyPolicy([]byte(`{"rules":[{"match":{"port":"2525"},"action":{"kind":"block"}}]}`)); err != nil {
		t.Fatal(err)
	}
	if err := a.addUserOnSource(sourceTestUser, "personal-in", sourceTestIP, sourceTestAssigned); err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Inbounds []struct {
			Tag, Protocol string
			Port          int
			Settings      struct {
				Clients []xrayClient
			}
		}
		Outbounds []struct{ Tag, Protocol, SendThrough string }
		Routing   struct {
			DomainStrategy string
			Rules          []struct {
				InboundTag, User, Protocol, IP []string
				Port, OutboundTag              string
			}
		}
	}
	blob := readSourceConfig(t, a)
	if err := json.Unmarshal(blob, &doc); err != nil {
		t.Fatal(err)
	}
	if len(doc.Inbounds) != 3 || len(doc.Outbounds) != 4 || doc.Outbounds[0].Tag != "direct" || doc.Outbounds[0].SendThrough != "" {
		t.Fatal("source grant added a listener or changed ordinary Direct")
	}
	tag, otherTag := inboundTagFor("personal-in", a.cfg.Inbound.Tag), inboundTagFor("other-in", a.cfg.Inbound.Tag)
	for _, in := range doc.Inbounds {
		switch in.Tag {
		case tag:
			if in.Protocol != "vless" || in.Port != 24441 || len(in.Settings.Clients) != 1 || in.Settings.Clients[0].Email != sourceTestUser.UserID {
				t.Fatal("wrong membership at the selected inbound")
			}
		case otherTag:
			if in.Port != 24442 || len(in.Settings.Clients) != 1 || in.Settings.Clients[0].Email != other.UserID {
				t.Fatal("the other inbound's membership changed")
			}
		}
	}
	bound := doc.Outbounds[3]
	if bound.Protocol != "freedom" || bound.SendThrough != sourceTestIP {
		t.Fatal("personal freedom exit has no exact source bind")
	}

	dnsFence, sharedDNS, smtp, policy, allow, finalBlock := -1, -1, -1, -1, -1, -1
	for i, r := range doc.Routing.Rules {
		identity := slices.Equal(r.User, []string{sourceTestUser.UserID})
		selected := slices.Equal(r.InboundTag, []string{tag})
		switch {
		case identity && selected && r.OutboundTag == "blocked" && slices.Equal(r.Protocol, []string{"dns"}):
			dnsFence = i
		case r.OutboundTag == "dns-out":
			sharedDNS = i
		case r.OutboundTag == "blocked" && r.Port == "25":
			smtp = i
		case r.OutboundTag == "blocked" && r.Port == "2525":
			policy = i
		case identity && selected && r.OutboundTag == bound.Tag && slices.Equal(r.IP, []string{"0.0.0.0/0"}):
			allow = i
		case identity && r.OutboundTag == "blocked" && len(r.InboundTag) == 0:
			finalBlock = i
		}
	}
	if doc.Routing.DomainStrategy != "IPIfNonMatch" || dnsFence < 0 || sharedDNS <= dnsFence ||
		smtp < 0 || policy <= smtp || allow <= policy || finalBlock <= allow {
		t.Fatal("DNS/deny rules and the personal no-fallback route are out of order")
	}
	if err := a.AddUserOn(sourceTestUser, []string{"personal-in"}); err != nil || !bytes.Equal(blob, readSourceConfig(t, a)) {
		t.Fatal("exact roster replay changed the personal source")
	}
	if err := a.AddUser(sourceTestUser); !errors.Is(err, errSourceScope) {
		t.Fatal("ordinary AddUser can replace the personal source")
	}
	alias := core.User{UserID: other.UserID, XrayUUID: sourceTestUser.XrayUUID}
	if err := a.AddUserOn(alias, []string{"other-in"}); !errors.Is(err, errSourceIdentity) {
		t.Fatal("another user could reuse the personal credential")
	}
	if err := a.ApplyPolicy([]byte(`{"rules":[{"match":{"port":"2525"},"action":{"kind":"direct"}}]}`)); !errors.Is(err, errSourceTopology) {
		t.Fatal("a new forwarding policy can replace the personal route")
	}
	if err := a.ApplyCascade([]byte(`{}`)); !errors.Is(err, errSourceTopology) {
		t.Fatal("a new cascade can replace the personal route")
	}
	if err := a.ApplyIdentifiedInbound("personal-in", 24441, []byte(`{"security":"none","subprotocol":"vmess"}`)); !errors.Is(err, errSourceTopology) {
		t.Fatal("the selected listener could be replaced with an incompatible protocol")
	}
	if !bytes.Equal(blob, readSourceConfig(t, a)) {
		t.Fatal("a rejected change modified the running drawing")
	}
	if err := a.RemoveUser(sourceTestUser.UserID); err != nil {
		t.Fatal(err)
	}
	if b := readSourceConfig(t, a); bytes.Contains(b, []byte(sourceTestIP)) || bytes.Contains(b, []byte(sourceTestUser.XrayUUID)) {
		t.Fatal("revocation left a personal route or credential")
	}
	if err := a.AddUserOn(sourceTestUser, []string{"personal-in"}); !errors.Is(err, errSourceScope) {
		t.Fatal("a late ordinary roster restored a withdrawn personal grant")
	}
	if err := a.addUserOnSource(sourceTestUser, "personal-in", sourceTestIP, sourceTestAssigned); err != nil {
		t.Fatal("explicit re-enrollment was refused")
	}
	if err := a.RetainInbounds([]string{"other-in"}); err != nil {
		t.Fatal(err)
	}
	applySourceTestInbounds(t, a)
	if err := a.AddUserOn(sourceTestUser, []string{"personal-in"}); !errors.Is(err, errSourceScope) {
		t.Fatal("recreating a retired inbound restored a withdrawn personal grant")
	}
}

func TestPersonalSourceRefusesUnprovedScope(t *testing.T) {
	for _, tc := range []struct {
		name, binding, ip string
		setup             func(*Adapter) error
	}{
		{name: "unknown binding", binding: "missing", ip: sourceTestIP},
		{name: "unassigned IPv4", binding: "personal-in", ip: "10.77.0.12"},
		{name: "IPv6", binding: "personal-in", ip: "::1"},
		{name: "cascade", binding: "personal-in", ip: sourceTestIP, setup: func(a *Adapter) error {
			return a.ApplyCascade([]byte(`{}`))
		}},
		{name: "routing policy override", binding: "personal-in", ip: sourceTestIP, setup: func(a *Adapter) error {
			return a.ApplyPolicy([]byte(`{"rules":[{"match":{"port":"2525"},"action":{"kind":"direct"}}]}`))
		}},
		{name: "not VLESS", binding: "personal-in", ip: sourceTestIP, setup: func(a *Adapter) error {
			return a.ApplyIdentifiedInbound("personal-in", 24441, []byte(`{"security":"none","subprotocol":"trojan"}`))
		}},
		{name: "WARP", binding: "personal-in", ip: sourceTestIP, setup: func(a *Adapter) error {
			return a.ApplyIdentifiedInbound("personal-in", 24441, []byte(`{"security":"none","warp":{"secretKey":"fixture","address":["172.16.0.2/32"]}}`))
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := multiAdapter(t)
			applySourceTestInbounds(t, a)
			if tc.setup != nil {
				if err := tc.setup(a); err != nil {
					t.Fatalf("cannot set up the case: %v", err)
				}
			}
			before := readSourceConfig(t, a)
			if err := a.addUserOnSource(sourceTestUser, tc.binding, tc.ip, sourceTestAssigned); err == nil ||
				!bytes.Equal(before, readSourceConfig(t, a)) {
				t.Fatal("unproved source grant replaced the running config")
			}
		})
	}
}

func TestPersonalSourcePublicIPv4RequiresLocalAssignment(t *testing.T) {
	a := multiAdapter(t)
	applySourceTestInbounds(t, a)
	const publicFixture = "203.0.113.11"
	if err := a.AddUserOnSource(sourceTestUser, "personal-in", publicFixture); !errors.Is(err, errSourceIPv4) {
		t.Fatal("a documentation address absent from local interfaces was accepted")
	}
	checks := 0
	assigned := func(ip netip.Addr) bool {
		checks++
		return ip.String() == publicFixture
	}
	for _, bad := range []string{"0.1.2.3", "240.0.0.1", "127.0.0.2", "169.254.1.2", "224.0.0.1", "::ffff:203.0.113.11", "203.000.113.11"} {
		if err := a.addUserOnSource(sourceTestUser, "personal-in", bad, assigned); !errors.Is(err, errSourceIPv4) {
			t.Fatalf("IPv4 validation accepted %q", bad)
		}
	}
	if checks != 0 {
		t.Fatal("noncanonical or forbidden addresses reached the assignment check")
	}
	if err := a.addUserOnSource(sourceTestUser, "personal-in", publicFixture, assigned); err != nil || checks != 1 ||
		!bytes.Contains(readSourceConfig(t, a), []byte(publicFixture)) {
		t.Fatalf("a canonical public IPv4 proved local by the fixture was refused: %v", err)
	}
}

func TestPersonalSourceRenderFailureWithdrawsFormerDirectGrant(t *testing.T) {
	c := &pickyCore{}
	a, _ := pickyAdapter(t, c)
	applySourceTestInbounds(t, a)
	if err := a.AddUserOn(sourceTestUser, []string{"personal-in"}); err != nil {
		t.Fatal(err)
	}
	c.mu.Lock()
	c.refuse = `"sendThrough":`
	c.mu.Unlock()
	if err := a.addUserOnSource(sourceTestUser, "personal-in", sourceTestIP, sourceTestAssigned); err == nil {
		t.Fatal("expected the synthetic render refusal")
	}
	if before := readSourceConfig(t, a); bytes.Contains(before, []byte(sourceTestUser.XrayUUID)) || !a.Healthy() {
		t.Fatal("failed activation left a fallback credential or stopped the surviving listeners")
	}
	if err := a.AddUserOn(sourceTestUser, []string{"personal-in"}); !errors.Is(err, errSourceScope) {
		t.Fatal("late ordinary roster restored the withdrawn credential")
	}
}

func TestPersonalSourceRejectedTransitionWithdrawsOnlyMatchingGrant(t *testing.T) {
	for _, tc := range []struct {
		name, inbound, ip string
		personal, policy  bool
		broad             bool
		want              error
	}{
		{name: "ordinary IPv4 missing", inbound: "personal-in", ip: "10.77.0.12", want: errSourceIPv4},
		{name: "personal IPv4 removed", inbound: "personal-in", ip: sourceTestIP, personal: true, want: errSourceIPv4},
		{name: "unknown inbound", inbound: "missing", ip: sourceTestIP, want: errSourceScope},
		{name: "incompatible policy", inbound: "personal-in", ip: sourceTestIP, policy: true, want: errSourceTopology},
		{name: "multi-inbound grant", inbound: "personal-in", ip: sourceTestIP, broad: true, want: errSourceScope},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, _ := pickyAdapter(t, &pickyCore{})
			applySourceTestInbounds(t, a)
			other := core.User{UserID: "bbbbbbbb-1111-4000-8000-000000000001", XrayUUID: "bbbbbbbb-3333-4000-8000-000000000003"}
			if err := a.AddUserOn(other, []string{"personal-in"}); err != nil {
				t.Fatal(err)
			}
			scope := []string{"personal-in"}
			if tc.broad {
				scope = append(scope, "other-in")
			}
			if err := a.AddUserOn(sourceTestUser, scope); err != nil {
				t.Fatal(err)
			}
			if tc.personal {
				if err := a.addUserOnSource(sourceTestUser, "personal-in", sourceTestIP, sourceTestAssigned); err != nil {
					t.Fatal(err)
				}
			}
			if tc.policy {
				if err := a.ApplyPolicy([]byte(`{"rules":[{"match":{"port":"2525"},"action":{"kind":"direct"}}]}`)); err != nil {
					t.Fatal(err)
				}
			}
			before := readSourceConfig(t, a)
			if !bytes.Contains(before, []byte(sourceTestUser.XrayUUID)) || !bytes.Contains(before, []byte(other.XrayUUID)) ||
				bytes.Contains(before, []byte(sourceTestIP)) != tc.personal {
				t.Fatal("the fixture did not start with both grants in the expected routing mode")
			}
			wrongCredential := sourceTestUser
			wrongCredential.XrayUUID = other.XrayUUID
			if err := a.addUserOnSource(wrongCredential, tc.inbound, tc.ip, sourceTestAssigned); !errors.Is(err, errSourceIdentity) ||
				!bytes.Equal(before, readSourceConfig(t, a)) {
				t.Fatal("a mismatched credential altered the current grant")
			}
			assigned := sourceTestAssigned
			if tc.personal {
				assigned = func(netip.Addr) bool { return false }
			}
			if err := a.addUserOnSource(sourceTestUser, tc.inbound, tc.ip, assigned); !errors.Is(err, tc.want) {
				t.Fatalf("transition returned %v, want %v", err, tc.want)
			}
			after := readSourceConfig(t, a)
			if bytes.Contains(after, []byte(sourceTestUser.XrayUUID)) || bytes.Contains(after, []byte(sourceTestIP)) ||
				!bytes.Contains(after, []byte(other.XrayUUID)) || !a.Healthy() {
				t.Fatal("the fail-closed restart retained the refused grant or lost the other client")
			}
			if err := a.AddUserOn(sourceTestUser, scope); !errors.Is(err, errSourceScope) {
				t.Fatal("the old roster restored Direct")
			}
		})
	}
}

func TestPersonalSourceRejectedTransitionStopsIfWithdrawalFails(t *testing.T) {
	c := &pickyCore{}
	a, _ := pickyAdapter(t, c)
	applySourceTestInbounds(t, a)
	if err := a.AddUserOn(sourceTestUser, []string{"personal-in"}); err != nil {
		t.Fatal(err)
	}
	if !a.Healthy() || !bytes.Contains(readSourceConfig(t, a), []byte(sourceTestUser.XrayUUID)) {
		t.Fatal("the fixture did not start with ordinary Direct")
	}
	c.mu.Lock()
	adds := c.adu
	c.mu.Unlock()
	checking := make(chan struct{})
	release := make(chan struct{})
	signalChecking := sync.OnceFunc(func() { close(checking) })
	finishCheck := sync.OnceFunc(func() { close(release) })
	defer finishCheck()
	a.mu.Lock()
	old := a.proc
	a.cfg.RunCmd = func(ctx context.Context, bin string, args ...string) ([]byte, error) {
		if len(args) > 0 && args[0] == "-test" {
			signalChecking()
			<-release
			return nil, errors.New("fixture rejected the withdrawal drawing")
		}
		return c.run(ctx, bin, args...)
	}
	a.mu.Unlock()

	done := make(chan error, 1)
	go func() { done <- a.addUserOnSource(sourceTestUser, "personal-in", "10.77.0.12", sourceTestAssigned) }()
	select {
	case <-checking:
	case <-time.After(5 * time.Second):
		t.Fatal("withdrawal did not reach config validation")
	}
	replay := make(chan error, 1)
	go func() { replay <- a.AddUserOn(sourceTestUser, []string{"personal-in"}) }()
	select {
	case err := <-replay:
		if !errors.Is(err, errSourceScope) {
			t.Errorf("concurrent roster replay returned %v, want source scope refusal", err)
		}
	case <-time.After(5 * time.Second):
		t.Error("the replay was not refused before the withdrawal finished")
	}
	// Let the synthetic validation fail while the adapter still holds restartMu.
	finishCheck()
	select {
	case err := <-done:
		if !errors.Is(err, errSourceIPv4) || !isRefused(err) || old.Running() || a.Healthy() {
			t.Fatalf("the refused withdrawal did not stop the old core: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the refused withdrawal could not stop the old core")
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.adu != adds {
		t.Fatal("concurrent replay reached the core API")
	}
}
