package nodeticket

import (
	"strings"
	"testing"
)

func TestRenderNetworkAndFileInstall(t *testing.T) {
	// References are inert literals. No installer is ever downloaded or invoked.
	in := Install{PanelURL: "https://panel.test/panel", Token: "bs_fixture", Address: "EXAMPLE.TEST:443", PanelIP: "192.0.2.1", PanelVersion: " v1.2.3-rc.1 ", ACMEEmail: "admin@domain.test", Engines: []string{"mtproto", "mieru", "naive", "hysteria", "xray", "amneziawg", "singbox", "xray"}, IncludeWeb: true, Hardening: Hardening{UFWLockdown: true, Fail2ban: true, RealisticFallback: true, SSHAllowlist: []string{"192.0.2.0/24", "2001:db8::1"}}}
	got, file, err := Command(in)
	// Canonical lines match buildInstallCommand from nodes.service.ts.
	lines := []string{"ICESLAB_NODE_REF=v1.2.3-rc.1 bash <(curl -fsSL https://raw.githubusercontent.com/icecompany-tech/iceslab/v1.2.3-rc.1/scripts/install-iceslab-node.sh)", "  --panel-url https://panel.test/panel", "  --bootstrap bs_fixture", "  --engines xray,hysteria,singbox,amneziawg,naive,mieru,mtproto,tproxy-server", "  --require-github-releases", "  --require-mieru-release", "  --require-mtg-release", "  --require-core-recipes", "  --panel-ip 192.0.2.1", "  --hysteria-domain example.test", "  --hysteria-email admin@domain.test", "  --harden-ufw", "  --fail2ban", "  --realistic-fallback", "  --ssh-allowlist 192.0.2.0/24,2001:db8::1"}
	if file || err != nil || got != strings.Join(lines, " \\\n") {
		t.Fatal("network command mismatch")
	}
	for _, address := range []string{"192.0.2.8:8443", "[2001:db8::1]:8443", "node"} {
		out, f, e := Command(Install{PanelURL: "http://127.0.0.1", Address: address, Token: "bs_fixture", PanelVersion: "v1.0.0+local", Engines: []string{"hysteria"}})
		if e != nil || !f || strings.Contains(out, "bs_fixture") || strings.Contains(out, "--panel-url") || strings.Contains(out, "--hysteria-") || !strings.Contains(out, "--payload-file /root/iceslab-node.payload") || !strings.Contains(out, "/main/") || !strings.HasPrefix(out, "# panel IP auto-detect failed:") {
			t.Fatal("file command mismatch")
		}
	}
	in.ACMEEmail = ""
	out, _, err := Command(in)
	if err != nil || !strings.HasPrefix(out, "# optional: --hysteria-email ") {
		t.Fatal("missing optional ACME note")
	}
}

func TestInstallCommandLiteralArguments(t *testing.T) {
	if v := shellArg("o'brien"); v != "'o'\"'\"'brien'" {
		t.Fatal("invalid quote escaping")
	}
	in := Install{PanelURL: "https://panel.test/path?view=1&lang=en", Token: "bs_fixture", ACMEEmail: "ops team@domain.test", Address: "node.domain.test", Engines: []string{"hysteria"}}
	out, _, err := Command(in)
	if err != nil || !strings.Contains(out, "--panel-url 'https://panel.test/path?view=1&lang=en'") || !strings.Contains(out, "--hysteria-email 'ops team@domain.test'") {
		t.Fatal("operator arguments were not rendered literally")
	}
	for _, bad := range []Install{{PanelURL: "file:///tmp/local"}, {PanelURL: "https://user@panel.test"}, {PanelURL: "https://panel.test", Token: "bf_wrong"}, {PanelURL: "http://panel.test", ACMEEmail: "foo\nbar"}, {PanelURL: "http://panel.test", Engines: []string{"unknown"}}, {PanelURL: "http://panel.test", PanelIP: "host.invalid"}} {
		if cmd, _, e := Command(bad); e == nil || cmd != "" {
			t.Fatal("invalid command accepted")
		}
	}
}
