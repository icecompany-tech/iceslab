package mirror_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"strings"
	"testing"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/mirror"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/render"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/snapshot"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
)

func cascadeFixture() snapshot.Snapshot {
	s := directFixture()
	a := s.DirectHosts[0]
	a.ID, a.NodeID, a.BindingID, a.Kind, a.CascadeID = "a", "n1", "b1", "cascade-vless", "c"
	a.Weight, a.Link.Host, a.Link.Name = 500, "a.example", "Вход 🇸🇪"
	b := a
	b.ID, b.NodeID, b.BindingID, b.Link.Host, b.Link.Name = "b", "n2", "b2", "b.example", "東京 🇯🇵"
	s.DirectHosts = []snapshot.DirectHost{a, b}
	s.DirectSettings = &snapshot.DirectSettings{}
	s.Squads[0].HostGrant.HostIDs = []string{"a"}
	s.Squads[1].HostGrant.HostIDs = []string{"b"}
	s.CascadeRecords = []snapshot.CascadeRecord{
		{Type: "plan", CascadeID: "c", Shape: "directions", Name: "Transit", Auto: true},
		{Type: "exit", CascadeID: "c", ExitKey: "de", Tag: 1, Name: "DE"},
		{Type: "exit", CascadeID: "c", ExitKey: "se", Tag: 3, Name: "SE"},
		{Type: "allow", CascadeID: "c", SquadID: "one", ExitKey: "se"},
		{Type: "policy", SquadID: "one", Tag: 2, Name: "Filter"},
	}
	return s
}

func TestPublishedCascadePoolACLAndWithdrawal(t *testing.T) {
	s := cascadeFixture()
	m := mirror.New(kernel.FixedClock(at))
	p := snapshot.NewPublisher(func(context.Context) (snapshot.Snapshot, error) { return s, nil }, kernel.FixedClock(at))
	publish := func() {
		t.Helper()
		changed, err := p.Rebuild(context.Background())
		if !changed || err != nil {
			t.Fatalf("publish: changed=%t err=%v", changed, err)
		}
		b := p.Current()
		v, err := snapshot.Decode(bytes.NewReader(b.Body))
		if err != nil {
			t.Fatal(err)
		}
		if err := m.Apply(b.Fingerprint, v, nil); err != nil {
			t.Fatal(err)
		}
	}
	line := func(host, tag, label string) string {
		return "vless://10000000-0000-" + tag + "-8000-000000000001@" + host + ".example:443?type=raw&security=none&encryption=none&flow=xtls-rprx-vision#" + render.EncodeURIComponent(label)
	}
	check := func(format string, lines ...string) {
		t.Helper()
		want := strings.Join(lines, "\n")
		if format == "plain" {
			want = base64.StdEncoding.EncodeToString([]byte(want))
		}
		got, err := m.DirectBody(testToken, format)
		if err != nil || got != want {
			t.Fatalf("unexpected %s cascade body: %v", format, err)
		}
	}
	se := line("a", "0003", "SE")
	policy := line("a", "0203", "SE · Filter")
	auto := line("b", "ffff", "⚡ Transit → Auto")
	de := line("b", "0001", "DE")
	publish()
	check("raw", se, policy, auto, de)
	check("plain", se, policy, auto, de)
	s.DirectHosts[0].Hidden = true
	publish()
	check("raw", auto, de) // hidden holder does not move its tags to the second node
	s.DirectHosts[0].Hidden = false
	s.DirectHosts[1].RawDisabled = true
	publish()
	check("raw", se, policy)
	check("plain", se, policy, auto, de)
	s.DirectHosts[1].RawDisabled = false
	s.CascadeRecords = append(s.CascadeRecords, snapshot.CascadeRecord{Type: "allow", CascadeID: "c", SquadID: "two", ExitKey: "de"})
	publish()
	check("raw", se, policy, de) // two restricted squads, covering both exits, still have no Auto
	s.Users[0].SquadIDs = []string{"one"}
	publish()
	check("raw", se, policy)
	s.CascadeRecords = append(s.CascadeRecords[:4], s.CascadeRecords[5:]...) // revoke the route policy
	publish()
	check("plain", se)
	s.CascadeRecords = append(s.CascadeRecords, snapshot.CascadeRecord{Type: "off", CascadeID: "c", SquadID: "one"})
	publish()
	check("raw", line("a", "4000", "Вход 🇸🇪")) // independently granted Xray host, cascade switched off
	s.Users[0].SquadIDs = nil
	publish()
	check("raw")
}

func TestGRELatePolicyGrantKeepsOnlyPlainCascadeRoutes(t *testing.T) {
	s := cascadeFixture()
	s.CascadeRecords[0].Gre = true
	s.CascadeRecords = s.CascadeRecords[:4]
	m := mirror.New(kernel.FixedClock(at))
	if err := m.Apply("gre-without-policy", s, nil); err != nil {
		t.Fatal(err)
	}
	plain, err := m.DirectBody(testToken, "raw")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(plain, "0203") || strings.Contains(plain, "Filter") || !strings.Contains(plain, "0003") {
		t.Fatalf("unexpected GRE routes before late policy grant: %q", plain)
	}

	// A later snapshot may contain a newly granted route policy for the same
	// squad. It must not turn the native GRE cascade into a tagged route.
	s.CascadeRecords = append(s.CascadeRecords, snapshot.CascadeRecord{Type: "policy", SquadID: "one", Tag: 2, Name: "Filter"})
	if err := m.Apply("gre-with-late-policy", s, nil); err != nil {
		t.Fatal(err)
	}
	late, err := m.DirectBody(testToken, "raw")
	if err != nil || late != plain {
		t.Fatalf("late GRE policy grant changed plain routes: before=%q after=%q err=%v", plain, late, err)
	}
}

func TestGRELatePolicyGrantForRestrictedSecondSquadKeepsItsPlainExit(t *testing.T) {
	s := cascadeFixture()
	s.Users[0].SquadIDs = []string{"two"}
	s.Squads[0].HostGrant.HostIDs = nil
	s.Squads[1].HostGrant.HostIDs = []string{"a"}
	s.CascadeRecords = []snapshot.CascadeRecord{
		{Type: "plan", CascadeID: "c", Shape: "directions", Name: "Transit", Gre: true},
		{Type: "exit", CascadeID: "c", ExitKey: "de", Tag: 1, Name: "DE"},
		{Type: "exit", CascadeID: "c", ExitKey: "se", Tag: 3, Name: "SE"},
		{Type: "allow", CascadeID: "c", SquadID: "two", ExitKey: "de"},
	}
	m := mirror.New(kernel.FixedClock(at))
	if err := m.Apply("gre-second-squad", s, nil); err != nil {
		t.Fatal(err)
	}
	plain, err := m.DirectBody(testToken, "raw")
	if err != nil || !strings.Contains(plain, "0001") || strings.Contains(plain, "0003") {
		t.Fatalf("second squad did not receive only its allowed plain GRE exit: %q err=%v", plain, err)
	}
	s.CascadeRecords = append(s.CascadeRecords, snapshot.CascadeRecord{Type: "policy", SquadID: "two", Tag: 2, Name: "Filter"})
	if err := m.Apply("gre-second-squad-late-policy", s, nil); err != nil {
		t.Fatal(err)
	}
	late, err := m.DirectBody(testToken, "raw")
	if err != nil || late != plain || strings.Contains(late, "0201") {
		t.Fatalf("late grant created a policy-tagged or changed GRE exit: before=%q after=%q err=%v", plain, late, err)
	}
}

func TestCascadeCompositeKeyMatchesFastifyMap(t *testing.T) {
	s := cascadeFixture()
	s.CascadeRecords = s.CascadeRecords[:2]
	s.CascadeRecords[0].Auto = false
	s.DirectHosts[0].Link.Name, s.DirectHosts[0].Link.Host = "A|B", "C"
	s.DirectHosts[1].Link.Name, s.DirectHosts[1].Link.Host = "A", "B|C"
	m := mirror.New(kernel.FixedClock(at))
	if err := m.Apply("fixture", s, nil); err != nil {
		t.Fatal(err)
	}
	raw, err := m.DirectBody(testToken, "raw")
	lines := strings.Split(raw, "\n")
	if err != nil || len(lines) != 2 || !strings.Contains(lines[0], "@C:443") || !strings.Contains(lines[1], "@B|C:443") {
		t.Fatal("two rows with one Fastify map key unexpectedly dealt apart")
	}
	for _, uri := range lines {
		if !strings.HasSuffix(uri, "#DE%20%C2%B7%20TCP") {
			t.Fatal("duplicate label not refreshed")
		}
	}
}

func TestSharedRouteLabelOnSameNodeWithCollidingKeys(t *testing.T) {
	s := cascadeFixture()
	s.CascadeRecords = s.CascadeRecords[:2]
	s.CascadeRecords[0].Auto = false
	network := "tcp"
	s.DirectHosts[0].Link.Network, s.DirectHosts[1].Link.Network = &network, &network
	s.DirectHosts[0].Link.Name, s.DirectHosts[0].Link.Host = "A|B", "C"
	s.DirectHosts[1].Link.Name, s.DirectHosts[1].Link.Host = "A", "B|C"
	s.DirectHosts[1].NodeID = s.DirectHosts[0].NodeID
	m := mirror.New(kernel.FixedClock(at))
	for _, collapse := range []bool{false, true} {
		s.DirectSettings.PerNode = collapse
		if err := m.Apply("fixture", s, nil); err != nil {
			t.Fatal(err)
		}
		body, err := m.DirectBody(testToken, "raw")
		want := 2
		if collapse {
			want = 1
		}
		if err != nil || strings.Count(body, "#DE%20%C2%B7%20A%7CB") != want || strings.Count(body, "vless://") != want {
			t.Fatal("shared tag lost its first host's label")
		}
	}
}

func TestCascadePerNodeChoosesPortBeforeFormatFilter(t *testing.T) {
	s := cascadeFixture()
	s.CascadeRecords = s.CascadeRecords[:3]
	s.CascadeRecords[0].Auto = false
	s.CascadeRecords[2].Name = "DE" // two frozen directions with the same displayed country
	s.DirectHosts[0].Link.Port = 8443
	s.DirectHosts[1].Link.Port = 443
	// Tags 1 and 3 have the same offset. Restrict each entry to one tag.
	s.CascadeRecords = append(s.CascadeRecords,
		snapshot.CascadeRecord{Type: "allow", CascadeID: "c", SquadID: "one", ExitKey: "se"},
		snapshot.CascadeRecord{Type: "allow", CascadeID: "c", SquadID: "two", ExitKey: "de"})
	s.DirectSettings.PerNode = true
	m := mirror.New(kernel.FixedClock(at))
	read := func(format string) string {
		t.Helper()
		if err := m.Apply("fixture", s, nil); err != nil {
			t.Fatal(err)
		}
		body, err := m.DirectBody(testToken, format)
		if err != nil {
			t.Fatal(err)
		}
		return body
	}
	raw := read("raw")
	if strings.Contains(raw, "\n") || !strings.Contains(raw, "@b.example:443") {
		t.Fatal("wrong representative for identical final labels")
	}
	s.DirectHosts[1].RawDisabled = true
	if read("raw") != "" || read("plain") != base64.StdEncoding.EncodeToString([]byte(raw)) {
		t.Fatal("format filter applied before collapse")
	}
	s.DirectHosts[1].Hidden = true
	if !strings.Contains(read("raw"), "@a.example:8443") {
		t.Fatal("hidden host consumed the visible representative")
	}
}

func TestSwitchedOffChainOnlyEntryBeforeRanking(t *testing.T) {
	for _, proto := range []string{"hysteria", "amneziawg"} {
		t.Run(proto, func(t *testing.T) {
			s := cascadeFixture()
			first := s.DirectHosts[0]
			first.Kind, first.CascadeID = "vless", ""
			gate := s.DirectHosts[1]
			gate.Kind, gate.CascadeID, gate.ChainGate = "unsupported", "", "c"
			gate.ProfileID = proto
			s.DirectHosts = []snapshot.DirectHost{first, gate}
			s.DirectSettings.EntryPoolSize = 1
			s.Squads[1].HostGrant.ProfileIDs = []string{proto}
			s.CascadeRecords = append(s.CascadeRecords, snapshot.CascadeRecord{Type: "off", CascadeID: "c", SquadID: "two"})
			m := mirror.New(kernel.FixedClock(at))
			verify := func(empty, unsupported bool) {
				t.Helper()
				if err := m.Apply("fixture", s, nil); err != nil {
					t.Fatal(err)
				}
				raw, err := m.DirectBody(testToken, "raw")
				if unsupported {
					if err != mirror.ErrDirectUnsupported || raw != "" {
						t.Fatal("incomplete subscription with a live unsupported adapter")
					}
					return
				}
				if err != nil || (raw == "") != empty {
					t.Fatalf("wrong chain gate: %v", err)
				}
			}
			verify(false, false)
			s.Users[0].SquadIDs = []string{"two"}
			verify(true, false)
			s.Users[0].SquadIDs = []string{"one", "two"}
			s.Squads[0].HostGrant.ProfileIDs = []string{"p", proto}
			s.Squads[0].HostGrant.HostIDs = []string{"a", "b"}
			verify(true, true)
		})
	}
}

func TestIncompleteCascadePublicationReturnsErrorAndRetainsGrants(t *testing.T) {
	s := cascadeFixture()
	m := mirror.New(kernel.FixedClock(at))
	if err := m.Apply("ready", s, nil); err != nil {
		t.Fatal(err)
	}
	s.CascadeRecords = s.CascadeRecords[1:] // reference without a plan
	if err := m.Apply("incomplete", s, nil); err == nil || m.Fingerprint() != "ready" {
		t.Fatal("partial revision accepted")
	}
	s = cascadeFixture()
	s.Users[0].SquadIDs = nil
	if err := m.Apply("withdrawn", s, nil); err != nil {
		t.Fatal(err)
	}
	if got, err := m.DirectBody(testToken, "raw"); err != nil || got != "" {
		t.Fatal("withdrawal missing after a failed revision")
	}
}

func TestCascadePolicyAutoAndLegacyChain(t *testing.T) {
	s := cascadeFixture()
	s.DirectHosts = s.DirectHosts[:1]
	s.Squads[1].HostGrant.HostIDs = []string{"a"} // open squad and restricted policy grant speak at the same entry
	m := mirror.New(kernel.FixedClock(at))
	tags := func(want string) {
		t.Helper()
		if err := m.Apply("fixture", s, nil); err != nil {
			t.Fatal(err)
		}
		body, err := m.DirectBody(testToken, "raw")
		if err != nil {
			t.Fatal(err)
		}
		var tags []string
		for _, uri := range strings.Split(body, "\n") {
			if uri != "" {
				tags = append(tags, strings.SplitN(uri, "-", 4)[2])
			}
		}
		if strings.Join(tags, ",") != want {
			t.Fatalf("got %v, want %s", tags, want)
		}
	}
	tags("ffff,fffd,0001,0003,0203")
	s.CascadeRecords[0].Shape = "balancer"
	tags("ffff,fffd,0001,0201,0003,0203") // legacy policies gate on entry only
	s.CascadeRecords[0].Shape = "chain"
	s.CascadeRecords = append(s.CascadeRecords[:2], s.CascadeRecords[3:]...)
	tags("0001,0201")
	held, err := m.Prepare(testToken, mirror.ClientRequest{Format: "raw"})
	if err != nil {
		t.Fatal("prepare chain")
	}
	s.CascadeRecords = s.CascadeRecords[:len(s.CascadeRecords)-1]
	tags("4000") // an ordinary legacy chain without policies uses its unmodified entry
	if _, err := m.RefreshSubscription(held, at); err == nil {
		t.Fatal("refresh exposed an untagged chain credential")
	}
	s.DirectHosts[0].Kind = "cascade-trojan"
	s.CascadeRecords[0].Shape = "directions"
	tags("4000") // never rewrite the Trojan password
}
