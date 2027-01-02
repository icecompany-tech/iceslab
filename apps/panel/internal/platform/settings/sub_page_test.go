package settings_test

import (
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/settings"
	"testing"
)

func TestPageOriginAndMount(t *testing.T) {
	env := map[string]string{"SUB_SNAPSHOT_URL": "https://snapshot.test", "SUB_TLS_CERT": "c", "SUB_TLS_KEY": "k", "SUB_TLS_CA": "ca", "PUBLIC_URL": "https://panel.test/", "SUBSCRIPTION_PATH_PREFIX": "/connect"}
	lookup := func(k string) (string, bool) { v, ok := env[k]; return v, ok }
	got, err := settings.SubFromEnv(lookup)
	if err != nil || got.PublicOrigin != "https://panel.test" || got.PathPrefix != "/connect" {
		t.Fatal(got.PublicOrigin, got.PathPrefix, err)
	}
	env["SUBSCRIPTION_PUBLIC_URL"] = "https://sub.test:8443/prefix/"
	got, err = settings.SubFromEnv(lookup)
	if err != nil || got.PublicOrigin != "https://sub.test:8443/prefix" {
		t.Fatal(got.PublicOrigin, err)
	}
	for _, v := range []string{"https://user:pw@host.test", "https://host.test/?query", "//host.test", "javascript:alert(1)"} {
		env["SUBSCRIPTION_PUBLIC_URL"] = v
		if _, err := settings.SubFromEnv(lookup); err == nil {
			t.Fatalf("accepted invalid public origin %q", v)
		}
	}
	delete(env, "SUBSCRIPTION_PUBLIC_URL")
	for _, v := range []string{"/a/b", "", "/api"} {
		env["SUBSCRIPTION_PATH_PREFIX"] = v
		if _, err := settings.SubFromEnv(lookup); err == nil {
			t.Fatalf("accepted invalid path %q", v)
		}
	}
}
