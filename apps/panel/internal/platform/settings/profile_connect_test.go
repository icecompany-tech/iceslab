package settings_test

import (
	"testing"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/settings"
)

func TestAPIStandProfileConnectPeers(t *testing.T) {
	values := map[string]string{
		"ICESLAB_STAND_PROFILE_CONNECT_PEERS": `{"svc.example:443":"192.0.2.10:443","[2001:db8::10]:8443":"[2001:db8::20]:8443"}`,
	}
	cfg, err := settings.APIStandFromEnv(standEnv(values))
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.ProfileConnectPeers) != 2 || cfg.ProfileConnectPeers["svc.example:443"] != "192.0.2.10:443" || cfg.ProfileConnectPeers["[2001:db8::10]:8443"] != "[2001:db8::20]:8443" {
		t.Fatalf("unexpected profile peers: %#v", cfg.ProfileConnectPeers)
	}
}

func TestAPIStandProfileConnectPeersDefaultEmpty(t *testing.T) {
	cfg, err := settings.APIStandFromEnv(standEnv(nil))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.ProfileConnectPeers == nil || len(cfg.ProfileConnectPeers) != 0 {
		t.Fatalf("default profile peers=%#v, want empty map", cfg.ProfileConnectPeers)
	}
}

func TestAPIStandProfileConnectPeersRejectsUnsafeValues(t *testing.T) {
	for name, raw := range map[string]string{
		"malformed json":             `["svc.example:443"]`,
		"source no port":             `{"svc.example":"192.0.2.10:443"}`,
		"source wildcard":            `{"*:443":"192.0.2.10:443"}`,
		"source unspecified":         `{"0.0.0.0:443":"192.0.2.10:443"}`,
		"source zone":                `{"[fe80::1%eth0]:443":"192.0.2.10:443"}`,
		"destination wildcard":       `{"svc.example:443":"0.0.0.0:443"}`,
		"destination multicast":      `{"svc.example:443":"224.0.0.1:443"}`,
		"destination unspecified v6": `{"svc.example:443":"[::]:443"}`,
		"destination zone":           `{"svc.example:443":"[fe80::1%eth0]:443"}`,
		"port zero":                  `{"svc.example:0":"192.0.2.10:0"}`,
		"port mismatch":              `{"svc.example:443":"192.0.2.10:8443"}`,
	} {
		t.Run(name, func(t *testing.T) {
			values := map[string]string{"ICESLAB_STAND_PROFILE_CONNECT_PEERS": raw}
			if _, err := settings.APIStandFromEnv(standEnv(values)); err == nil {
				t.Fatal("unsafe profile peer mapping accepted")
			}
		})
	}
}
