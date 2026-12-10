package preview

import (
	"context"
	"net/http"
	"net/url"
	"os"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/snapshot"
)

func TestPreviewReadsSavedPostgresSettingsWithoutWritingDraft(t *testing.T) {
	dsn := os.Getenv("ICESLAB_PREVIEW_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("requires migrated ICESLAB_PREVIEW_TEST_DATABASE_URL")
	}
	address, err := url.Parse(dsn)
	if err != nil || address.Hostname() != "127.0.0.1" || address.Path != "/iceslab_preview_test" || address.RawQuery != "" {
		t.Fatal("expected dedicated iceslab_preview_test database on IPv4 loopback")
	}
	db, err := pgxpool.New(t.Context(), dsn)
	if err != nil {
		t.Fatal("open dedicated fixture")
	}
	t.Cleanup(db.Close)
	tx, err := db.Begin(t.Context())
	if err != nil {
		t.Fatal("begin settings fixture transaction")
	}
	t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
	for _, row := range []struct{ key, value string }{
		{"brandName", `"PostgreSQL brand"`},
		{"subscriptionProfileTitle", `"PostgreSQL title"`},
		{"defaultLocale", `"ru"`},
		{"subscriptionPageLocale", `"en"`},
		{"subscriptionPageApps", `["happ"]`},
		{"subscriptionDeadTexts", `{"expired":{"en":"Saved SQL expired text"}}`},
		{"subscriptionPublicHost", `"other-origin.example.test"`},
	} {
		if _, err := tx.Exec(t.Context(), `INSERT INTO app_settings(key,value,updated_at) VALUES($1,$2::jsonb,now())
		ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value`, row.key, row.value); err != nil {
			t.Fatal("seed isolated preview settings")
		}
	}
	f := startFixture(t, func(ctx context.Context) (*snapshot.PublicSettings, *snapshot.PageSettings, error) {
		return snapshot.ReadPreviewSettings(ctx, tx)
	})
	withDraft := f.mint(t, http.MethodPost, issuePath, `{"state":"expired","draft":{"subscriptionDeadTexts":{"expired":{"en":"Only this draft"}}}}`, "operator")
	html := f.page(t, withDraft.RequestURI())
	has(t, html, "PostgreSQL title", "Only this draft", "https://subscription.example.test/connect/preview-token")
	lacks(t, html, "Saved SQL expired text", "other-origin.example.test")
	saved := f.mint(t, http.MethodGet, issuePath+"?state=expired", "", "operator")
	html = f.page(t, saved.RequestURI())
	has(t, html, "Saved SQL expired text")
	lacks(t, html, "Only this draft")
}
