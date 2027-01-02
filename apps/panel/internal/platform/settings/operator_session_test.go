package settings_test

import (
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/settings"
	"testing"
	"time"
)

func TestIsolatedSessionConfiguration(t *testing.T) {
	values := map[string]string{"NODE_ENV": "production", "JWT_EXPIRES_IN": "bad", "LOGIN_LOCKOUT_FAILURES": "9"}
	check := func() settings.APIStand {
		t.Helper()
		cfg, err := settings.APIStandFromEnv(standEnv(values))
		if err != nil {
			t.Fatal(err)
		}
		return cfg
	}
	base := check().Session
	if base.SecureCookie || base.TokenTTL != 24*time.Hour || base.LockoutFailures != 10 || base.LockoutDuration != 5*time.Minute || base.LockoutWindow != 10*time.Minute {
		t.Fatal(base)
	}
	for k, v := range map[string]string{"NODE_ENV": "production", "JWT_EXPIRES_IN": "1.5 days", "LOGIN_LOCKOUT_FAILURES": "7", "LOGIN_LOCKOUT_WINDOW_MIN": "20", "LOGIN_LOCKOUT_DURATION_MIN": "3"} {
		values["ICESLAB_STAND_"+k] = v
	}
	got := check().Session
	if !got.SecureCookie || got.TokenTTL != 36*time.Hour || got.LockoutFailures != 7 || got.LockoutDuration != 3*time.Minute || got.LockoutWindow != 20*time.Minute {
		t.Fatal(got)
	}
	for _, v := range []string{"", "1", "unbounded", "9999999999999999999999999 years"} {
		values["ICESLAB_STAND_JWT_EXPIRES_IN"] = v
		if _, err := settings.APIStandFromEnv(standEnv(values)); err == nil {
			t.Errorf("accepted duration %q", v)
		}
	}
}
