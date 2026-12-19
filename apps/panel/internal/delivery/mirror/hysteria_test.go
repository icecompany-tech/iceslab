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

func TestPublishedHysteriaBodyAndRevocation(t *testing.T) {
	s := directFixture()
	u := &s.Users[0]
	u.Credentials.XrayUUID = ""
	u.Credentials.HysteriaPassword = "p+ /?#"
	h := &s.DirectHosts[0]
	h.Kind, h.NodeID, h.BindingID = "unsupported", "node", "binding"
	h.Link.Host, h.Link.Name = "[2001:db8::1]", "Нода A"
	h.Hysteria = &render.HysteriaOptions{ObfsPassword: "a ~+", UpMbps: "40", DownMbps: "20", PortRange: "1000-2000", PinSHA256: "test-pin"}
	s.DirectSettings = &snapshot.DirectSettings{}
	m := mirror.New(kernel.FixedClock(at))
	p := snapshot.NewPublisher(func(context.Context) (snapshot.Snapshot, error) { return s, nil }, kernel.FixedClock(at))
	publish := func() {
		t.Helper()
		ok, err := p.Rebuild(context.Background())
		if err != nil || !ok {
			t.Fatalf("publication: %t %v", ok, err)
		}
		b := p.Current()
		rows, err := snapshot.Decode(bytes.NewReader(b.Body))
		if err != nil {
			t.Fatal(err)
		}
		if rows.DirectHosts[0].Kind != "unsupported" {
			t.Fatal("v1 marker changed")
		}
		if err := m.Apply(b.Fingerprint, rows, nil); err != nil {
			t.Fatal(err)
		}
	}
	check := func(format, want string) {
		t.Helper()
		if format == "plain" {
			want = base64.StdEncoding.EncodeToString([]byte(want))
		}
		body, err := m.DirectBody(testToken, format)
		if err != nil || body != want {
			t.Fatalf("unexpected %s body: %v", format, err)
		}
	}
	const first = "hysteria2://p%2B%20%2F%3F%23@[2001:db8::1]:443/?sni=%5B2001%3Adb8%3A%3A1%5D&obfs=salamander&obfs-password=a+%7E%2B&upmbps=40&downmbps=20&mport=1000-2000&insecure=1&pinSHA256=test-pin#%D0%9D%D0%BE%D0%B4%D0%B0%20A"
	publish()
	check("raw", first)
	check("plain", first)
	h.Hysteria.PinSHA256 = "rotated"
	h.RawDisabled = true
	publish()
	check("raw", "")
	check("plain", strings.Replace(first, "test-pin", "rotated", 1))
	u.Credentials.HysteriaPassword = ""
	h.RawDisabled = false
	publish()
	want := strings.Replace(strings.Replace(first, "p%2B%20%2F%3F%23", "", 1), "test-pin", "rotated", 1)
	check("raw", want)
	s.Users[0].SquadIDs = nil
	publish()
	check("plain", "")
}

func TestDuplicateXrayAndHysteriaNamesBeforeVisibility(t *testing.T) {
	s := directFixture()
	s.DirectSettings = &snapshot.DirectSettings{}
	x := s.DirectHosts[0]
	x.NodeID, x.BindingID = "node", "xray-binding"
	hy := x
	hy.ID, hy.BindingID, hy.Kind = "hy", "hy-binding", "unsupported"
	hy.Hysteria = &render.HysteriaOptions{}
	s.DirectHosts = []snapshot.DirectHost{x, hy}
	s.Squads[0].HostGrant.HostIDs = []string{"h", "hy"}
	s.Users[0].Credentials.HysteriaPassword = "only-hy"
	m := mirror.New(kernel.FixedClock(at))
	read := func() string {
		t.Helper()
		if err := m.Apply("fixture", s, nil); err != nil {
			t.Fatal(err)
		}
		body, err := m.DirectBody(testToken, "raw")
		if err != nil {
			t.Fatal(err)
		}
		return body
	}
	lines := strings.Split(read(), "\n")
	if len(lines) != 2 || !strings.HasSuffix(lines[0], "#Fixture%20%C2%B7%20TCP") || !strings.HasSuffix(lines[1], "#Fixture%20%C2%B7%20Hysteria2") {
		t.Fatal("protocol labels do not disambiguate the endpoints")
	}
	s.DirectHosts[0].Hidden = true
	if got := read(); got != lines[1] {
		t.Fatal("hidden Xray stopped participating in naming")
	}
	s.Users[0].Credentials.XrayUUID = ""
	if got := read(); !strings.HasSuffix(got, "#Fixture") {
		t.Fatal("absent Xray endpoint still participates in naming")
	}
}

func TestHysteriaChainLabelsAndSpeakingSquads(t *testing.T) {
	s := cascadeFixture()
	s.DirectHosts = s.DirectHosts[:1]
	h := &s.DirectHosts[0]
	h.CascadeID, h.ChainGate, h.Kind = "", "c", "unsupported"
	h.Hysteria = &render.HysteriaOptions{}
	s.Users[0].Credentials.HysteriaPassword = "hy-pass"
	s.Squads[1].HostGrant.HostIDs = []string{"a"}
	s.CascadeRecords[0].Auto = false
	plan, de, se := s.CascadeRecords[0], s.CascadeRecords[1], s.CascadeRecords[2]
	off := snapshot.CascadeRecord{Type: "off", CascadeID: "c", SquadID: "one"}
	off2 := off
	off2.SquadID = "two"
	m := mirror.New(kernel.FixedClock(at))
	check := func(label string, rows ...snapshot.CascadeRecord) {
		t.Helper()
		s.CascadeRecords = rows
		if err := m.Apply("fixture", s, nil); err != nil {
			t.Fatal(err)
		}
		want := ""
		if label != "" {
			want = "hysteria2://hy-pass@a.example:443/?sni=a.example#" + render.EncodeURIComponent(label)
		}
		body, err := m.DirectBody(testToken, "raw")
		if err != nil || body != want {
			t.Fatalf("wrong HY2 chain line for %q: %v", label, err)
		}
	}
	check("Вход 🇸🇪", plan)
	check("DE", plan, de)
	check("⚡ Transit → Auto", plan, de, se, off)
	check("", plan, de, se, off, off2)
	check("SE", plan, se)
	plan.Shape = "chain"
	check("Вход 🇸🇪", plan, de)
}

func TestMixedXrayHysteriaEntryReachAndPerNode(t *testing.T) {
	s := cascadeFixture()
	a, b := &s.DirectHosts[0], &s.DirectHosts[1]
	b.Kind, b.CascadeID, b.NodeID = "unsupported", "", a.NodeID
	b.Hysteria = &render.HysteriaOptions{}
	b.Link.Name, b.Link.Port = "DE", 80
	s.Users[0].Credentials.HysteriaPassword = "hy-pass"
	m := mirror.New(kernel.FixedClock(at))
	read := func() []string {
		t.Helper()
		if err := m.Apply("fixture", s, nil); err != nil {
			t.Fatal(err)
		}
		body, err := m.DirectBody(testToken, "raw")
		if err != nil {
			t.Fatal(err)
		}
		if body == "" {
			return nil
		}
		return strings.Split(body, "\n")
	}
	lines := read()
	if len(lines) != 6 || !strings.Contains(lines[0], "-ffff-") || !strings.HasPrefix(lines[5], "hysteria2://hy-pass@") {
		t.Fatal("HY2 binding failed to contribute its open squad to the Xray entry")
	}
	s.DirectSettings.PerNode = true
	lines = read()
	if len(lines) != 5 {
		t.Fatal("Xray and HY2 not collapsed by final name")
	}
	for _, line := range lines {
		if !strings.HasPrefix(line, "vless://") {
			t.Fatal("lower-port HY2 displaced Xray")
		}
	}
	a.RawDisabled = true
	if len(read()) != 0 {
		t.Fatal("format-off winner replaced after collapse")
	}
	a.RawDisabled = false
	s.Users[0].Credentials.XrayUUID = ""
	lines = read()
	if len(lines) != 1 || !strings.HasSuffix(lines[0], "#DE") || !strings.HasPrefix(lines[0], "hysteria2://") {
		t.Fatal("missing Xray credential hid or renamed HY2")
	}
	s.Users[0].Credentials.XrayUUID = "10000000-0000-4000-8000-000000000001"
	s.Squads[1].HostGrant.HostIDs = []string{"elsewhere"}
	lines = read()
	if len(lines) != 2 || !strings.Contains(lines[0], "-0003-") || !strings.Contains(lines[1], "-0203-") {
		t.Fatal("withdrawn HY2 host grant still speaks at the Xray entry")
	}
}
