package settings

import (
	"encoding/json"
	"fmt"
	"net"
	"net/netip"
	"strconv"
	"strings"
)

// APIStand holds the isolated operator stores and the origin clients use for subscriptions.
type APIStand struct {
	Settings
	Session                  OperatorSession
	GitHubRepo               string
	GitHubToken              string
	PanelOrigin              string
	PublicOrigin             string
	PathPrefix               string
	BootstrapPerMinute       int
	HeartbeatPerMinute       int
	PanelPublicIP, ACMEEmail string
	ProfileConnectPeers      map[string]string
}

func profileConnectPeersFromEnv(lookup func(string) (string, bool)) (map[string]string, error) {
	raw, ok := lookup("PROFILE_CONNECT_PEERS")
	if !ok || strings.TrimSpace(raw) == "" {
		return map[string]string{}, nil
	}
	var peers map[string]string
	if err := json.Unmarshal([]byte(raw), &peers); err != nil || peers == nil {
		return nil, fmt.Errorf("PROFILE_CONNECT_PEERS must be a JSON object")
	}
	result := make(map[string]string, len(peers))
	for source, destination := range peers {
		host, port, err := net.SplitHostPort(source)
		if err != nil || host == "" || host == "*" || !validTCPPort(port) {
			return nil, fmt.Errorf("PROFILE_CONNECT_PEERS contains an invalid source")
		}
		if sourceIP, err := netip.ParseAddr(host); err == nil {
			if sourceIP.Zone() != "" || sourceIP.IsUnspecified() || sourceIP.IsMulticast() {
				return nil, fmt.Errorf("PROFILE_CONNECT_PEERS contains an invalid source")
			}
		} else if strings.Contains(host, "%") {
			return nil, fmt.Errorf("PROFILE_CONNECT_PEERS contains an invalid source")
		}
		literal, err := netip.ParseAddrPort(destination)
		if err != nil || literal.Addr().Zone() != "" || literal.Addr().IsUnspecified() || literal.Addr().IsMulticast() || !literal.IsValid() || literal.Port() == 0 || strconv.Itoa(int(literal.Port())) != port {
			return nil, fmt.Errorf("PROFILE_CONNECT_PEERS contains an invalid destination")
		}
		result[source] = literal.String()
	}
	return result, nil
}

func validTCPPort(port string) bool {
	n, err := strconv.ParseUint(port, 10, 16)
	return err == nil && n > 0
}

func APIStandFromEnv(lookup func(string) (string, bool)) (APIStand, error) {
	base, err := UserUpdateStandFromEnv(lookup)
	if err != nil {
		return APIStand{}, err
	}
	stand := func(key string) (string, bool) { return lookup("ICESLAB_STAND_" + key) }
	if raw, ok := stand("API_TRUST_PROXY_HOPS"); ok {
		hops, err := strconv.Atoi(strings.TrimSpace(raw))
		if err != nil || hops < 0 || hops > maxHops {
			return APIStand{}, fmt.Errorf("ICESLAB_STAND_API_TRUST_PROXY_HOPS must be between 0 and %d", maxHops)
		}
		base.TrustProxyHops = hops
	}
	origin, prefix, err := subscriptionAddress(stand)
	if err != nil {
		return APIStand{}, fmt.Errorf("stand subscription address: %w", err)
	}
	base.Snapshot, err = snapshotFromEnv(stand)
	if err != nil {
		return APIStand{}, fmt.Errorf("stand snapshot: %w", err)
	}
	if !base.Snapshot.On() {
		base.Snapshot.HWIDMaxDevices, err = hwidMaxDevices(stand)
		if err != nil {
			return APIStand{}, fmt.Errorf("stand device limit: %w", err)
		}
	}
	panelOrigin, _, err := subscriptionAddress(func(key string) (string, bool) {
		if key != "PUBLIC_URL" {
			return "", false
		}
		return stand(key)
	})
	if err != nil {
		return APIStand{}, fmt.Errorf("stand panel origin: %w", err)
	}
	repo, _ := stand("GITHUB_REPO")
	token, _ := stand("GITHUB_TOKEN")
	session, err := operatorSessionFromEnv(stand)
	if err != nil {
		return APIStand{}, err
	}
	limit := 10
	if raw, ok := stand("RATE_LIMIT_BOOTSTRAP_PER_MIN"); ok {
		limit, err = strconv.Atoi(strings.TrimSpace(raw))
		if err != nil || limit < 1 {
			return APIStand{}, fmt.Errorf("RATE_LIMIT_BOOTSTRAP_PER_MIN must be a positive integer")
		}
	}
	heartbeatLimit := 120
	if raw, ok := stand("RATE_LIMIT_HEARTBEAT_PER_MIN"); ok {
		heartbeatLimit, err = strconv.Atoi(strings.TrimSpace(raw))
		if err != nil || heartbeatLimit < 1 {
			return APIStand{}, fmt.Errorf("RATE_LIMIT_HEARTBEAT_PER_MIN must be a positive integer")
		}
	}
	ip, _ := stand("PANEL_PUBLIC_IP")
	ip = strings.TrimSpace(ip)
	if ip != "" {
		if addr, e := netip.ParseAddr(ip); e != nil || addr.Zone() != "" {
			return APIStand{}, fmt.Errorf("PANEL_PUBLIC_IP must be an IP address")
		}
	}
	email, _ := stand("ACME_DEFAULT_EMAIL")
	peers, err := profileConnectPeersFromEnv(stand)
	if err != nil {
		return APIStand{}, fmt.Errorf("stand profile connect peers: %w", err)
	}
	return APIStand{BootstrapPerMinute: limit, HeartbeatPerMinute: heartbeatLimit, PanelPublicIP: ip, ACMEEmail: strings.TrimSpace(email), ProfileConnectPeers: peers, PanelOrigin: panelOrigin, Session: session, Settings: base, PublicOrigin: origin, PathPrefix: prefix, GitHubRepo: repo, GitHubToken: token}, nil
}
