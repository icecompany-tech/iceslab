package addressinventory

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
)

type reflector struct {
	ID   string     `json:"id"`
	URL  string     `json:"url"`
	IPv4 netip.Addr `json:"ipv4"`
	IPv6 netip.Addr `json:"ipv6"`
	uri  *url.URL
	port uint16
}

var observerID = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_-]{0,31}$`)

func parseReflectors(raw string) ([]reflector, error) {
	if raw == "" {
		return nil, nil
	}
	var pair []reflector
	dec := json.NewDecoder(strings.NewReader(raw))
	dec.DisallowUnknownFields()
	if len(raw) > 4096 || dec.Decode(&pair) != nil || len(pair) != 2 || dec.Decode(new(json.RawMessage)) != io.EOF {
		return nil, errors.New("address inventory requires exactly two HTTPS reflectors")
	}
	for n := range pair {
		r := &pair[n]
		u, err := url.Parse(r.URL)
		if err != nil || !observerID.MatchString(r.ID) || u.Scheme != "https" || u.Hostname() == "" ||
			u.User != nil || u.RawQuery != "" || u.ForceQuery || strings.Contains(r.URL, "#") {
			return nil, errors.New("invalid address reflector ID or HTTPS URL")
		}
		port := uint64(443)
		if u.Port() != "" {
			port, err = strconv.ParseUint(u.Port(), 10, 16)
		}
		if err != nil || port == 0 {
			return nil, errors.New("invalid address reflector port")
		}
		r.uri, r.port = u, uint16(port)
		if literal, err := netip.ParseAddr(u.Hostname()); err == nil {
			configured := &r.IPv6
			if literal.Is4() {
				configured = &r.IPv4
			}
			if configured.IsValid() && *configured != literal {
				return nil, errors.New("address reflector URL and destination disagree")
			}
			*configured = literal
			if (literal.Is4() && r.IPv6.IsValid()) || (!literal.Is4() && r.IPv4.IsValid()) {
				return nil, errors.New("literal reflector URL cannot represent both families")
			}
		}
		if (!r.IPv4.IsValid() && !r.IPv6.IsValid()) ||
			(r.IPv4.IsValid() && (!r.IPv4.Is4() || !reflectorDestination(r.IPv4))) ||
			(r.IPv6.IsValid() && (!r.IPv6.Is6() || r.IPv6.Is4In6() || !reflectorDestination(r.IPv6))) {
			return nil, errors.New("address reflector requires fixed destination IPs for its families")
		}
	}
	if strings.EqualFold(pair[0].ID, pair[1].ID) || strings.EqualFold(strings.TrimSuffix(pair[0].uri.Hostname(), "."), strings.TrimSuffix(pair[1].uri.Hostname(), ".")) ||
		(pair[0].IPv4.IsValid() && pair[0].IPv4 == pair[1].IPv4) || (pair[0].IPv6.IsValid() && pair[0].IPv6 == pair[1].IPv6) {
		return nil, errors.New("address reflectors must have distinct IDs, hosts and destination IPs")
	}
	return pair, nil
}

func reflectorDestination(ip netip.Addr) bool {
	return ip.Zone() == "" && (ip.IsGlobalUnicast() || ip.IsLoopback())
}

type boundDial func(context.Context, sourceAddress, netip.AddrPort) (net.Conn, error)

func measure(ctx context.Context, r reflector, source sourceAddress, dial boundDial, tlsConfig *tls.Config) (netip.Addr, error) {
	dst := r.IPv6
	if source.prefix.Addr().Is4() {
		dst = r.IPv4
	}
	if !dst.IsValid() {
		return netip.Addr{}, errors.New("reflector has no destination for the source family")
	}
	if tlsConfig == nil {
		tlsConfig = &tls.Config{MinVersion: tls.VersionTLS12}
	}
	transport := &http.Transport{
		TLSClientConfig: tlsConfig, DisableKeepAlives: true, DisableCompression: true, MaxResponseHeaderBytes: 8192,
		DialContext: func(c context.Context, _, _ string) (net.Conn, error) {
			return dial(c, source, netip.AddrPortFrom(dst, r.port))
		},
	}
	client := http.Client{
		Transport: transport,
		Timeout:   4 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, r.URL, nil)
	if err != nil {
		return netip.Addr{}, err
	}
	res, err := client.Do(req)
	if err != nil {
		return netip.Addr{}, err
	}
	defer res.Body.Close()
	const maxReply = 128
	body, err := io.ReadAll(io.LimitReader(res.Body, maxReply+1))
	if err != nil || len(body) > maxReply || res.StatusCode != http.StatusOK {
		return netip.Addr{}, errors.New("invalid reflector response")
	}
	ip, err := netip.ParseAddr(strings.TrimSpace(string(body)))
	if err != nil || !ip.IsGlobalUnicast() || ip.IsPrivate() || ip.Zone() != "" || ip.Is4In6() || ip.Is4() != dst.Is4() {
		return netip.Addr{}, errors.New("invalid reflector address")
	}
	return ip, nil
}
