package geosets

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/netip"
	"net/url"
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	ruleSourceLimit = 1 << 20
	MaxRuleEntries  = 16384
)

var (
	ErrRuleURL = errors.New("expected a public HTTPS list URL")
	ruleLabel  = regexp.MustCompile(`(?i)^[a-z0-9_](?:[a-z0-9_-]{0,61}[a-z0-9_])?$`)
)

// CheckRuleURL and the matching dial policy apply to the initial URL and redirects.
func CheckRuleURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || strings.Contains(raw, "#") || checkURL(raw) != nil {
		return ErrRuleURL
	}
	if ip, err := netip.ParseAddr(strings.TrimSuffix(u.Hostname(), ".")); err == nil && !allowedRuleIP(ip) {
		return ErrRuleURL
	}
	return nil
}

var blockedRuleRanges = []netip.Prefix{
	netip.MustParsePrefix("192.0.0.0/24"), netip.MustParsePrefix("192.0.2.0/24"), netip.MustParsePrefix("192.88.99.0/24"),
	netip.MustParsePrefix("198.18.0.0/15"), netip.MustParsePrefix("198.51.100.0/24"), netip.MustParsePrefix("203.0.113.0/24"),
	netip.MustParsePrefix("2001::/23"), netip.MustParsePrefix("2002::/16"), netip.MustParsePrefix("3fff::/20"),
}

var publicRuleIPv6 = netip.MustParsePrefix("2000::/3")

func allowedRuleIP(ip netip.Addr) bool {
	if ip.Zone() != "" || !allowedIP(ip) || ip.Is6() && !publicRuleIPv6.Contains(ip) {
		return false
	}
	for _, prefix := range blockedRuleRanges {
		if prefix.Contains(ip) {
			return false
		}
	}
	return true
}

// RuleEntry accepts the same entries in operator input and downloaded lists.
func RuleEntry(kind, entry string) (item []byte, ok bool) {
	length := 0
	for _, r := range entry {
		if unicode.IsControl(r) || r == '\u2028' || r == '\u2029' {
			return nil, false
		}
		length++
		if r > 0xffff {
			length++
		}
	}
	if length == 0 || length > 1024 {
		return nil, false
	}
	if kind == "ip" {
		if strings.Contains(entry, "%") {
			return nil, false
		}
		prefix, err := netip.ParsePrefix(entry)
		if err != nil {
			ip, err := netip.ParseAddr(entry)
			if err != nil {
				return nil, false
			}
			prefix = netip.PrefixFrom(ip, ip.BitLen())
		}
		return cidrItem(prefix.Addr().AsSlice(), prefix.Bits()), true
	}
	if kind != "domain" {
		return nil, false
	}
	prefix, value, found := strings.Cut(entry, ":")
	if !found {
		if _, err := netip.ParseAddr(entry); err == nil {
			return nil, false
		}
		prefix, value = "domain", entry
	}
	if value == "" {
		return nil, false
	}
	var code byte
	switch prefix {
	case "domain", "full":
		if len(value) > 253 {
			return nil, false
		}
		for _, label := range strings.Split(value, ".") {
			if !ruleLabel.MatchString(label) {
				return nil, false
			}
		}
		code = 2
		if prefix == "full" {
			code = 3
		}
	case "keyword":
		if strings.ContainsFunc(value, unicode.IsSpace) {
			return nil, false
		}
		code = 0
	case "regexp":
		if _, err := regexp.Compile(value); err != nil || strings.Contains(value, "(?<") {
			return nil, false
		}
		code = 1
	default:
		return nil, false
	}
	return field([]byte{8, code}, 18, []byte(value)), true
}

type ruleDownload struct {
	entries []string
	dat     []byte
	broken  string
}

func fetchRuleSource(ctx context.Context, client *http.Client, address, geoKind string) ruleDownload {
	broken := func(reason string) ruleDownload { return ruleDownload{broken: reason} }
	if CheckRuleURL(address) != nil {
		return broken(ErrRuleURL.Error())
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		return broken(ErrRuleURL.Error())
	}
	resp, err := client.Do(req)
	if err != nil {
		return broken("could not read list source")
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return broken(fmt.Sprintf("list source returned HTTP %d", resp.StatusCode))
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, ruleSourceLimit+1))
	if err != nil {
		return broken("could not read list source")
	}
	if len(raw) > ruleSourceLimit {
		return broken("list source exceeds size limit")
	}
	if !utf8.Valid(raw) {
		return broken("list source is not UTF-8")
	}

	kind := "domain"
	if geoKind == "geoip" {
		kind = "ip"
	}
	list := field(nil, 10, []byte("LIST"))
	result := ruleDownload{entries: []string{}}
	rawText := strings.TrimPrefix(string(raw), "\ufeff")
	for line, value := range strings.Split(rawText, "\n") {
		entry := strings.TrimSpace(value)
		if entry == "" {
			continue
		}
		item, ok := RuleEntry(kind, entry)
		if !ok || len(result.entries) == MaxRuleEntries {
			return broken(fmt.Sprintf("invalid %s entry at line %d", kind, line+1))
		}
		list = field(list, 18, item)
		result.entries = append(result.entries, entry)
	}
	result.dat = field(nil, 10, list)
	return result
}
