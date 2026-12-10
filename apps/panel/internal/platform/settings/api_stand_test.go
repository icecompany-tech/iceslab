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
