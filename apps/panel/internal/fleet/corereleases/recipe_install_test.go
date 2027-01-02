package corereleases

import (
	"testing"
)

func TestResolveRecipeInstallValidatesImmutableShape(t *testing.T) {
	good := []byte(`{"engine":"tproxy-server","commit":"0123456789abcdef0123456789abcdef01234567"}`)
	got, err := ResolveRecipeInstall("tproxy-server", good)
	if err != nil || got.Engine != "tproxy-server" || string(got.Recipe) != string(good) {
		t.Fatalf("valid recipe rejected: %#v %v", got, err)
	}
	for _, tc := range []struct{ name, engine, body string }{
		{"unknown engine", "unknown", string(good)},
		{"mismatch", "naive", string(good)},
		{"extra field", "tproxy-server", `{"engine":"tproxy-server","commit":"0123456789abcdef0123456789abcdef01234567","x":"y"}`},
		{"missing field", "tproxy-server", `{"engine":"tproxy-server"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := ResolveRecipeInstall(tc.engine, []byte(tc.body)); err == nil {
				t.Fatal("expected RECIPE_INVALID")
			}
		})
	}
}
