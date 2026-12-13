package settings_test

import (
	"testing"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/settings"
)

func TestAPIStandSettings(t *testing.T) {
	cfg, err := settings.APIStandFromEnv(standEnv(map[string]string{"API_TS_BACKEND": "invalid", "PUBLIC_URL": "https://ordinary.test", "HWID_MAX_DEVICES_PER_USER": "3"}))
	if err != nil || cfg.TSBackend != nil || cfg.PublicOrigin != "" || cfg.PathPrefix != "/sub" || cfg.Snapshot.On() || cfg.Snapshot.HWIDMaxDevices != 1000 {
		t.Fatal("independent defaults", err)
	}
	values := map[string]string{"ICESLAB_STAND_PUBLIC_URL": "https://stand.test/", "ICESLAB_STAND_SUBSCRIPTION_PATH_PREFIX": "/plan", "ICESLAB_STAND_HWID_MAX_DEVICES_PER_USER": "5"}
	cfg, err = settings.APIStandFromEnv(standEnv(values))
	if err != nil || cfg.PublicOrigin != "https://stand.test" || cfg.PathPrefix != "/plan" || cfg.Snapshot.HWIDMaxDevices != 5 {
		t.Fatal("stand-specific overrides", err)
	}
	values["ICESLAB_STAND_API_SNAPSHOT_LISTEN"] = "127.0.0.1:3101"
	if _, err = settings.APIStandFromEnv(standEnv(values)); err == nil {
		t.Fatal("partial mTLS configuration accepted")
	}
}

func TestNodeInstallStandSettings(t *testing.T) {
	values := map[string]string{"RATE_LIMIT_BOOTSTRAP_PER_MIN": "1", "PANEL_PUBLIC_IP": "192.0.2.1", "ACME_DEFAULT_EMAIL": "ambient@example.test"}
	cfg, err := settings.APIStandFromEnv(standEnv(values))
	if err != nil || cfg.BootstrapPerMinute != 10 || cfg.PanelPublicIP != "" || cfg.ACMEEmail != "" {
		t.Fatal("unexpected bootstrap defaults", err)
	}
	values["ICESLAB_STAND_RATE_LIMIT_BOOTSTRAP_PER_MIN"] = "3"
	values["ICESLAB_STAND_PANEL_PUBLIC_IP"] = " 2001:db8::1 "
	values["ICESLAB_STAND_ACME_DEFAULT_EMAIL"] = " ops@example.test "
	cfg, err = settings.APIStandFromEnv(standEnv(values))
	if err != nil || cfg.BootstrapPerMinute != 3 || cfg.PanelPublicIP != "2001:db8::1" || cfg.ACMEEmail != "ops@example.test" {
		t.Fatal("unexpected scoped bootstrap settings", err)
	}
	values["ICESLAB_STAND_RATE_LIMIT_BOOTSTRAP_PER_MIN"] = "0"
	if _, err = settings.APIStandFromEnv(standEnv(values)); err == nil {
		t.Fatal("accepted disabled bootstrap budget")
	}
	values["ICESLAB_STAND_RATE_LIMIT_BOOTSTRAP_PER_MIN"] = "1"
	values["ICESLAB_STAND_PANEL_PUBLIC_IP"] = "invalid"
	if _, err = settings.APIStandFromEnv(standEnv(values)); err == nil {
		t.Fatal("accepted invalid IP")
	}
}

func TestAPIStandProxyHops(t *testing.T) {
	values := map[string]string{"API_TRUST_PROXY_HOPS": "5"}
	cfg, err := settings.APIStandFromEnv(standEnv(values))
	if err != nil || cfg.TrustProxyHops != 0 {
		t.Fatalf("default hops=%d err=%v", cfg.TrustProxyHops, err)
	}
	const key = "ICESLAB_STAND_API_TRUST_PROXY_HOPS"
	for raw, want := range map[string]int{"0": 0, "2": 2, "8": 8} {
		values[key] = raw
		cfg, err = settings.APIStandFromEnv(standEnv(values))
		if err != nil || cfg.TrustProxyHops != want {
			t.Fatalf("hops=%d want=%d err=%v", cfg.TrustProxyHops, want, err)
		}
	}
	for _, raw := range []string{"", "-1", "9", "invalid"} {
		values[key] = raw
		if _, err = settings.APIStandFromEnv(standEnv(values)); err == nil {
			t.Fatalf("accepted invalid hops %q", raw)
		}
	}
}

func TestHeartbeatRateSettings(t *testing.T) {
	cfg, err := settings.APIStandFromEnv(standEnv(nil))
	if err != nil || cfg.HeartbeatPerMinute != 120 {
		t.Fatalf("heartbeat default=%d err=%v, want 120", cfg.HeartbeatPerMinute, err)
	}
	values := map[string]string{"ICESLAB_STAND_RATE_LIMIT_HEARTBEAT_PER_MIN": "240"}
	cfg, err = settings.APIStandFromEnv(standEnv(values))
	if err != nil || cfg.HeartbeatPerMinute != 240 {
		t.Fatalf("heartbeat override=%d err=%v, want 240", cfg.HeartbeatPerMinute, err)
	}
	values["ICESLAB_STAND_RATE_LIMIT_HEARTBEAT_PER_MIN"] = "0"
	if _, err = settings.APIStandFromEnv(standEnv(values)); err == nil {
		t.Fatal("accepted disabled heartbeat budget")
	}
}
