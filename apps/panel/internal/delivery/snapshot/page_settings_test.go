package snapshot_test

import (
	"bytes"
	"reflect"
	"slices"
	"testing"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/snapshot"
)

func TestPageSettingsProjectionAndLegacySnapshot(t *testing.T) {
	ctx, tx, exec := projectionTables(t)
	fullConfigTables(exec)
	read := func() *snapshot.DirectSettings {
		t.Helper()
		settings, err := snapshot.ReadDirectSettings(ctx, tx)
		if err != nil || settings == nil || settings.Page == nil {
			t.Fatalf("read page settings: %v", err)
		}
		return settings
	}
	if got := read().Page; !reflect.DeepEqual(got, &snapshot.PageSettings{}) {
		t.Fatal("missing rows did not project current defaults")
	}
	exec(`INSERT INTO app_settings(key,value) VALUES
		('defaultLocale', '"ru"'),
		('subscriptionPageLocale', '"en"'),
		('subscriptionPublicHost', '"HTTPS://sub.example.test:65535"'),
		('subscriptionPageApps', '["wgQuick","clashVerge","xkeen"]'),
		('subscriptionDeadTexts', '{"expired":{"en":"  Test expired  ","ru":"Пора продлить"},"limited":{"en":"Traffic used"},"disabled":{"ru":"\uFEFF"},"revoked":{"en":"outside contract"}}'),
		('auditTestSecretFixture', '"unrelated-storage-fixture"')`)
	wantApps := []string{"wgQuick", "clashVerge", "xkeen"}
	want := &snapshot.PageSettings{
		DefaultLocale: "ru", PageLocale: "en", PublicHost: "sub.example.test:65535",
		AppIDs: &wantApps,
		DeadTexts: &snapshot.PageDeadTexts{
			Expired: &snapshot.PageLocalizedText{RU: "Пора продлить", EN: "  Test expired  "},
			Limited: &snapshot.PageLocalizedText{EN: "Traffic used"},
		},
	}
	if got := read().Page; !reflect.DeepEqual(got, want) {
		t.Fatal("wrong public projection or unsupported text reached it")
	}
	exec(`UPDATE app_settings SET value='[]' WHERE key='subscriptionPageApps'`)
	settings := read()
	if settings.Page.AppIDs == nil || *settings.Page.AppIDs == nil || len(*settings.Page.AppIDs) != 0 {
		t.Fatal("explicitly empty app list was lost")
	}

	image := sample()
	image.DirectHosts = []snapshot.DirectHost{}
	image.DirectSettings = settings
	lines, err := snapshot.Lines(image)
	if err != nil || bytes.Contains(lines, []byte("unrelated-storage-fixture")) {
		t.Fatalf("v1 exported an unrelated setting: %v", err)
	}
	for _, desired := range []*snapshot.PageSettings{settings.Page, nil} {
		image.DirectSettings.Page = desired
		data, err := snapshot.Encode(image)
		if err != nil {
			t.Fatal(err)
		}
		got, err := snapshot.Decode(bytes.NewReader(data))
		if err != nil || got.DirectSettings == nil || !reflect.DeepEqual(got.DirectSettings.Page, desired) {
			t.Fatalf("v1 changed old/empty semantics: %v", err)
		}
	}

	set := func(key, value string) {
		t.Helper()
		exec(`UPDATE app_settings SET value=$2::jsonb WHERE key=$1`, key, value)
	}
	for _, host := range []string{`"sub.example.test:0"`, `"sub.example.test:65536"`,
		`"https://sub.example.test/path"`, `"https://a@sub.example.test"`} {
		set("subscriptionPublicHost", host)
		if read().Page.PublicHost != "" {
			t.Fatal("unsupported subscription host was projected")
		}
	}
	set("defaultLocale", `"RU"`)
	set("subscriptionPageLocale", `"fr"`)
	for _, apps := range []string{"null", `["wgQuick", null]`, `["unknown"]`, `["happ v2raytun"]`, `{"id":"happ"}`} {
		set("subscriptionPageApps", apps)
		if read().Page.AppIDs != nil {
			t.Fatal("unsupported app list should use defaults")
		}
	}
	set("subscriptionPageApps", `["happ","hiddify"]`)
	exec(`UPDATE app_settings SET value = jsonb_build_object(
		'expired', jsonb_build_object('en', repeat('x', 2*1024*1024), 'ru', 'Still valid'),
		'limited', jsonb_build_object('en', repeat('🧪', 201)),
		'disabled', jsonb_build_object('en', 'Other branch'),
		'unknown', jsonb_build_object('marker', 'never-copy-this-field'))
		WHERE key='subscriptionDeadTexts'`)
	got := read().Page
	if got.DefaultLocale != "" || got.PageLocale != "" || got.AppIDs == nil ||
		!slices.Equal(*got.AppIDs, []string{"happ", "hiddify"}) || !reflect.DeepEqual(got.DeadTexts, &snapshot.PageDeadTexts{
		Expired: &snapshot.PageLocalizedText{RU: "Still valid"}, Disabled: &snapshot.PageLocalizedText{EN: "Other branch"},
	}) {
		t.Fatal("oversized/malformed setting blocked valid sibling settings")
	}
}
