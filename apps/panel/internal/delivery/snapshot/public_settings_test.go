package snapshot_test

import (
	"bytes"
	"reflect"
	"testing"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/snapshot"
)

func TestPublicSettingsProjectionAndV1Compatibility(t *testing.T) {
	ctx, tx, exec := projectionTables(t)
	fullConfigTables(exec)
	read := func() *snapshot.DirectSettings {
		t.Helper()
		settings, err := snapshot.ReadDirectSettings(ctx, tx)
		if err != nil || settings.Public == nil {
			t.Fatalf("public settings projection missing: %v", err)
		}
		return settings
	}
	if got := read().Public; !reflect.DeepEqual(got, &snapshot.PublicSettings{UpdateIntervalHours: 24}) {
		t.Fatal("missing settings should project the default refresh interval")
	}
	exec(`INSERT INTO app_settings(key,value) VALUES
		('subscriptionProfileTitle', '"Test title"'),
		('brandName', '"Test brand"'),
		('subscriptionSupportUrl', '"https://support.example.test/faq"'),
		('subscriptionAnnounceTemplate', '"{{TRAFFIC_LEFT}} left"'),
		('subscriptionUpdateIntervalHours', '12.9')`)
	want := &snapshot.PublicSettings{
		ProfileTitle: new("Test title"), BrandName: "Test brand", SupportURL: "https://support.example.test/faq",
		AnnounceTemplate: "{{TRAFFIC_LEFT}} left", UpdateIntervalHours: 12,
	}
	settings := read()
	if !reflect.DeepEqual(settings.Public, want) {
		t.Fatal("public settings projection differs from stored metadata")
	}

	image := sample()
	image.DirectHosts = []snapshot.DirectHost{}
	for _, expected := range []*snapshot.PublicSettings{want, nil} {
		settings.Public = expected
		image.DirectSettings = settings
		encoded, err := snapshot.Encode(image)
		if err != nil {
			t.Fatal(err)
		}
		decoded, err := snapshot.Decode(bytes.NewReader(encoded))
		if err != nil {
			t.Fatal(err)
		}
		if decoded.DirectSettings == nil || !reflect.DeepEqual(decoded.DirectSettings.Public, expected) {
			t.Fatal("v1 lost public settings or the distinction from an older producer")
		}
	}

	exec(`UPDATE app_settings SET value = to_jsonb(repeat('x', 2*1024*1024)) WHERE key = 'subscriptionAnnounceTemplate'`)
	exec(`UPDATE app_settings SET value = to_jsonb(repeat('🧪', 33)) WHERE key = 'brandName'`)
	exec(`UPDATE app_settings SET value = '{"unrelated":"legacy"}' WHERE key = 'subscriptionSupportUrl'`)
	exec(`UPDATE app_settings SET value = '1000000' WHERE key = 'subscriptionUpdateIntervalHours'`)
	want.BrandName, want.SupportURL, want.AnnounceTemplate, want.UpdateIntervalHours = "", "", "", 24
	image.DirectSettings = read()
	if !reflect.DeepEqual(image.DirectSettings.Public, want) {
		t.Fatal("oversized or malformed setting affected neighboring fields")
	}
	encoded, err := snapshot.Encode(image)
	if err != nil {
		t.Fatal(err)
	}
	decoded, err := snapshot.Decode(bytes.NewReader(encoded))
	if err != nil || len(decoded.Users) != len(image.Users) {
		t.Fatalf("bad settings prevented publication of the other subscribers: %v", err)
	}
}
