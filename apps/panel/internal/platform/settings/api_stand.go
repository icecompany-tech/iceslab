package settings

import (
	"fmt"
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
}

func APIStandFromEnv(lookup func(string) (string, bool)) (APIStand, error) {
	base, err := UserUpdateStandFromEnv(lookup)
	if err != nil {
		return APIStand{}, err
	}
	stand := func(key string) (string, bool) { return lookup("ICESLAB_STAND_" + key) }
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
	return APIStand{BootstrapPerMinute: limit, HeartbeatPerMinute: heartbeatLimit, PanelPublicIP: ip, ACMEEmail: strings.TrimSpace(email), PanelOrigin: panelOrigin, Session: session, Settings: base, PublicOrigin: origin, PathPrefix: prefix, GitHubRepo: repo, GitHubToken: token}, nil
}
