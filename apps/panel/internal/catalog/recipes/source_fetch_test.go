package recipes

import (
	"context"
	"testing"
)

func TestValidateRecipeSourceURL(t *testing.T) {
	for _, raw := range []string{"http://example.test/index.json", "https://user:pass@example.test/index.json", "file:///tmp/recipes.json"} {
		if _, err := validateRecipeSourceURL(raw); err == nil { t.Fatalf("accepted unsafe source %q", raw) }
	}
	if _, err := validateRecipeSourceURL("https://example.test/index.json"); err != nil { t.Fatal(err) }
}

func TestValidateSourceHostRejectsPrivateLiteral(t *testing.T) {
	for _, host := range []string{"127.0.0.1", "10.0.0.1", "::1"} {
		if err := validateSourceHost(context.Background(), host); err == nil { t.Fatalf("accepted private host %q", host) }
	}
}
