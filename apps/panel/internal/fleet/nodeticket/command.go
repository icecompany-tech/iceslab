package nodeticket

import (
	"errors"
	"net"
	"net/netip"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"unicode"
)

// Hardening is the subset of node settings consumed by the install command.
type Hardening struct {
	UFWLockdown, Fail2ban, RealisticFallback bool
	SSHAllowlist                             []string
}

// Install contains resolved settings. An empty PanelIP means that detection
// failed and the operator must supply it. Rendering never performs network I/O.
type Install struct {
	PanelURL, Token, Address, PanelIP, ACMEEmail, PanelVersion string
	Engines                                                    []string
	IncludeWeb                                                 bool
	Hardening                                                  Hardening
}

var (
	releaseVersion = regexp.MustCompile("^[0-9]+[.][0-9]+[.][0-9]+(-[0-9A-Za-z.]+)?$")
	plainArg       = regexp.MustCompile("^[-a-zA-Z0-9_./:@%+,=]+$")
)

// shellArg keeps normal Fastify output byte-identical and quotes operator-
// supplied shell metacharacters as one literal Bash argument.
func shellArg(s string) string {
	if plainArg.MatchString(s) {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", "'\"'\"'") + "'"
}

func acmeHost(address string) string {
	host := strings.TrimSpace(address)
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	host = strings.ToLower(strings.TrimSuffix(strings.TrimPrefix(host, "["), "]"))
	if !strings.Contains(host, ".") {
		return ""
	}
	if _, err := netip.ParseAddr(host); err == nil {
		return ""
	}
	return host
}

// Command returns the command and whether it needs the file shown by the
// panel. The ticket is never placed in a command for an HTTP panel.
func Command(in Install) (string, bool, error) {
	u, err := url.Parse(in.PanelURL)
	if err != nil || u.Hostname() == "" || u.User != nil || (u.Scheme != "http" && u.Scheme != "https") {
		return "", false, errors.New("invalid installation panel URL")
	}
	file := u.Scheme != "https"
	if !file && !networkToken.MatchString(in.Token) {
		return "", false, errors.New("invalid installation ticket")
	}
	for _, v := range append([]string{in.PanelURL, in.Address, in.ACMEEmail}, in.Hardening.SSHAllowlist...) {
		if strings.IndexFunc(v, unicode.IsControl) >= 0 {
			return "", false, errors.New("invalid control character in installation settings")
		}
	}
	flags := []string{"--payload-file /root/iceslab-node.payload"}
	if !file {
		flags = []string{"--panel-url " + shellArg(in.PanelURL), "--bootstrap " + in.Token}
	}
	engineNames := []string{"xray", "hysteria", "singbox", "amneziawg", "naive", "mieru", "mtproto"}
	for _, e := range in.Engines {
		if !slices.Contains(engineNames, e) {
			return "", false, errors.New("unknown installation engine")
		}
	}
	selected := make([]string, 0, len(engineNames)+1)
	has := func(e string) bool { return slices.Contains(in.Engines, e) }
	for _, e := range engineNames {
		if has(e) {
			selected = append(selected, e)
		}
	}
	if in.IncludeWeb {
		selected = append(selected, "tproxy-server")
	}
	if len(selected) > 0 {
		flags = append(flags, "--engines "+strings.Join(selected, ","))
	}
	if has("xray") || has("singbox") || has("hysteria") {
		flags = append(flags, "--require-github-releases")
	}
	if has("mieru") {
		flags = append(flags, "--require-mieru-release")
	}
	if has("mtproto") {
		flags = append(flags, "--require-mtg-release")
	}
	if in.IncludeWeb || has("naive") || has("amneziawg") {
		flags = append(flags, "--require-core-recipes")
	}
	var notes []string
	if in.PanelIP != "" {
		if ip, parseErr := netip.ParseAddr(in.PanelIP); parseErr != nil || ip.Zone() != "" {
			return "", false, errors.New("invalid public IP")
		}
		flags = append(flags, "--panel-ip "+in.PanelIP)
	} else {
		flags = append(flags, "--panel-ip YOUR_PANEL_PUBLIC_IP")
		notes = append(notes, "# panel IP auto-detect failed: replace YOUR_PANEL_PUBLIC_IP below with the panel public IP")
	}
	if domain := acmeHost(in.Address); has("hysteria") && domain != "" {
		flags = append(flags, "--hysteria-domain "+shellArg(domain))
		if email := strings.TrimSpace(in.ACMEEmail); email != "" {
			flags = append(flags, "--hysteria-email "+shellArg(email))
		} else {
			notes = append(notes, "# optional: --hysteria-email you@domain, the ACME account's contact")
		}
	}
	if in.Hardening.UFWLockdown {
		flags = append(flags, "--harden-ufw")
	}
	if in.Hardening.Fail2ban {
		flags = append(flags, "--fail2ban")
	}
	if in.Hardening.RealisticFallback {
		flags = append(flags, "--realistic-fallback")
	}
	if len(in.Hardening.SSHAllowlist) > 0 {
		flags = append(flags, "--ssh-allowlist "+shellArg(strings.Join(in.Hardening.SSHAllowlist, ",")))
	}
	ver := strings.TrimSpace(in.PanelVersion)
	if len(ver) > 0 && (ver[0] == 'v' || ver[0] == 'V') {
		ver = ver[1:]
	}
	ref, env := "main", ""
	if releaseVersion.MatchString(ver) {
		ref = "v" + ver
		env = "ICESLAB_NODE_REF=" + ref + " "
	}
	line := env + "bash <(curl -fsSL https://raw.githubusercontent.com/icecompany-tech/iceslab/" + ref + "/scripts/install-iceslab-node.sh)"
	lines := []string{line}
	for _, f := range flags {
		lines = append(lines, "  "+f)
	}
	notes = append(notes, strings.Join(lines, " \\\n"))
	return strings.Join(notes, "\n"), file, nil
}
