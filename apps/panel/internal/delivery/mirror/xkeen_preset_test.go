package mirror_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/mirror"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/render"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/snapshot"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
)

func TestXKeenPresetListRefusalsAcrossApplies(t *testing.T) {
	s := clientFilesFixture()
	m := mirror.New(kernel.FixedClock(at))
	own := "selected"
	s.Users[0].CustomRoutingPresetID = &own
	full := s.DirectSettings.Full
	checkRefusal := func(code, message string) {
		t.Helper()
		body, err := m.DirectBody(testToken, "xkeen")
		var refusal *kernel.Refusal
		if body != "" || !errors.As(err, &refusal) || refusal.Code != code || refusal.Message != message {
			t.Fatalf("unexpected XKeen refusal: %v", err)
		}
	}

	// A snapshot built without the optional records keeps the original error.
	installConfigSnapshot(t, m, s)
	if body, err := m.DirectBody(testToken, "xkeen"); body != "" || !errors.Is(err, mirror.ErrConfigUnavailable) {
		t.Fatalf("old snapshot: %v", err)
	}

	full.OwnPresetListFailures = map[string]snapshot.PresetListFailure{
		own: snapshot.PresetListMissing, "unselected": snapshot.PresetListMissing,
	}
	installConfigSnapshot(t, m, s)
	checkRefusal("DEVICE_RULE_LIST_UNAVAILABLE", "A referenced device rule list is unavailable")
	if body, err := m.DirectBody(testToken, "xrayjson"); body != "" || !errors.Is(err, mirror.ErrConfigUnavailable) {
		t.Fatalf("other format: %v", err)
	}

	if body, err := m.RequestBody(testToken, mirror.ClientRequest{Format: "xkeen", Routing: "proxy-all"}); err != nil || body == "" {
		t.Fatalf("explicit builtin routing: %v", err)
	}

	full.MihomoUnavailable = true
	installConfigSnapshot(t, m, s)
	checkRefusal("DEVICE_RULE_LIST_UNAVAILABLE", "A referenced device rule list is unavailable")
	if body, err := m.RequestBody(testToken, mirror.ClientRequest{Format: "xkeen", Routing: "proxy-all"}); body != "" || !errors.Is(err, mirror.ErrConfigUnavailable) {
		t.Fatalf("explicit preset still needs the global domain lists: %v", err)
	}
	full.MihomoUnavailable = false
	missingFingerprint, err := snapshot.Fingerprint(s)
	if err != nil {
		t.Fatal(err)
	}
	full.OwnPresetListFailures[own] = snapshot.PresetListTooLarge
	largeFingerprint, err := snapshot.Fingerprint(s)
	if err != nil || largeFingerprint == missingFingerprint {
		t.Fatalf("changing only the refusal reason must change the fingerprint: %v", err)
	}
	installConfigSnapshot(t, m, s)
	checkRefusal("DEVICE_RULE_LIST_UNAVAILABLE", "Device routing rules exceed the client file limit")

	full.XrayRulesUnavailable = true
	installConfigSnapshot(t, m, s)
	checkRefusal("DEVICE_RULE_LIST_UNAVAILABLE", "Device routing rules exceed the client file limit")
	full.XrayRulesUnavailable = false
	s.Users[0].RevokedAt = &at
	installConfigSnapshot(t, m, s)
	checkRefusal("FORBIDDEN", "Subscription is revoked")

	delete(full.OwnPresetListFailures, own)
	full.OwnPresets = map[string][]render.DeviceRouteRule{own: {{Match: []string{"domain:fixture.example"}, Action: "proxy"}}}
	installConfigSnapshot(t, m, s)
	checkRefusal("FORBIDDEN", "Subscription is revoked")

	s.Users[0].RevokedAt = nil
	installConfigSnapshot(t, m, s)
	if body, err := m.DirectBody(testToken, "xkeen"); err != nil || !strings.Contains(body, "fixture.example") {
		t.Fatalf("restored preset: %v", err)
	}

	// A later old-style snapshot also clears the previous state.
	full.OwnPresets, full.OwnPresetListFailures = nil, nil
	installConfigSnapshot(t, m, s)
	if body, err := m.DirectBody(testToken, "xkeen"); body != "" || !errors.Is(err, mirror.ErrConfigUnavailable) {
		t.Fatalf("after old-style refresh: %v", err)
	}
}
