package recipes

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/google/uuid"
	catalog "github.com/icecompany-tech/iceslab/apps/panel/internal/catalog/contract"
)

func TestRecipeSlugMatchesProfileExportContract(t *testing.T) {
	id := "12345678-1234-4234-8234-123456789abc"
	if got := recipeSlug(" My REALITY / Profile ", id); got != "my-reality-profile" {
		t.Fatalf("slug = %q", got)
	}
	if got := recipeSlug("!!!", id); got != "profile-12345678" {
		t.Fatalf("fallback slug = %q", got)
	}
}

func TestProfileRecipeNeverExportsSecrets(t *testing.T) {
	id := uuid.New()
	p := catalog.Profile{ID: id, Name: "Reality", Protocol: "xray", Config: json.RawMessage(`{"security":"reality","realityPrivateKey":"secret","uuid":"private","network":"ws","path":"/edge"}`)}
	r, err := profileRecipe(p)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(r)
	text := string(b)
	for _, secret := range []string{"realityPrivateKey", "private", "uuid"} {
		if strings.Contains(text, secret) {
			t.Fatalf("recipe leaked %q: %s", secret, text)
		}
	}
	if r["protocol"] != "xray" || r["apply"] == nil {
		t.Fatalf("unexpected recipe: %#v", r)
	}
}
