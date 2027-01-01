package corereleases

import (
	"errors"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/corereleases/sqlcgen"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/nodecreate"
)

func TestInstallSelectionArchAndRefusalContracts(t *testing.T) {
	for _, arch := range []string{"amd64", "arm64", "armv7"} {
		if !containsArch(arch) {
			t.Fatalf("expected supported architecture %q", arch)
		}
	}
	if containsArch("386") {
		t.Fatal("unexpected unsupported architecture")
	}
	err := selectionRefusal("ARTIFACT_URL_REQUIRED")
	refusal, ok := err.(*InstallSelectionError)
	if !ok || refusal.Code != "ARTIFACT_URL_REQUIRED" || refusal.Error() != refusal.Code {
		t.Fatalf("unexpected refusal: %#v", err)
	}
}
func TestInstallSelectionBuiltinAssetURL(t *testing.T) {
	v := mVersion{Version: "1.2.3", Tag: "v1.2.3", Repository: strPtr("owner/repo"), Assets: []mAsset{{Arch: "amd64", File: "tool-linux-amd64", SHA: strPtr("0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"), Verified: true}}}
	a := v.Assets[0]
	url := a.URL
	if url == "" {
		url = artifactURLForSelection(v, a)
	}
	if url != "https://github.com/owner/repo/releases/download/v1.2.3/tool-linux-amd64" {
		t.Fatalf("unexpected builtin asset URL: %q", url)
	}
}

func artifactURLForSelection(v mVersion, a mAsset) string {
	return nodecreate.ArtifactURL(textOr(v.Repository, ""), v.Tag, a.File, "")
}

func strPtr(v string) *string { return &v }

func TestInstallSelectionManagedCatalogVisibility(t *testing.T) {
	e := primary["xray"]
	p := defaults(e)
	fixture := []sqlcgen.ManagedReleasesRow{
		{Version: "26.3.27", Visibility: "hidden"},
		{Version: "26.4.1", Tag: "v26.4.1", Origin: "discovered", Visibility: "auto", Assets: []byte(`[{"arch":"amd64","file":"a","url":"https://github.com/o/r/releases/download/v26.4.1/a","verified":true,"sha256":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"}]`)},
		{Version: "26.4.2", Tag: "v26.4.2", Origin: "discovered", Visibility: "auto", Assets: []byte(`[{"arch":"amd64","file":"a","url":"https://github.com/o/r/releases/download/v26.4.2/a","verified":true,"sha256":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"}]`)},
	}
	state, err := managedState(e, p, fixture)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		label, arch string
		ok          bool
	}{
		{"26.3.27", "amd64", false},
		{"v26.3.27", "amd64", false},
		{"26.4.1", "amd64", false},
		{"26.4.2", "arm64", false},
		{"v26.4.2", "amd64", true},
	} {
		got, err := selectManagedInstall(state, tc.label, tc.arch)
		if tc.ok {
			if err != nil || got.Engine != "xray" || got.Version != "26.4.2" || got.Arch != tc.arch {
				t.Errorf("visible choice %s/%s did not resolve: %v", tc.label, tc.arch, err)
			}
		} else {
			assertInstallSelectionRefused(t, err)
		}
	}
	bad := mVersion{Version: "26.3.27", Compatible: false, Visible: []string{"amd64"}}
	_, err = selectManagedInstall(mState{Entry: e, Versions: []mVersion{bad}}, bad.Version, "amd64")
	assertInstallSelectionRefused(t, err)
}

func TestInstallSelectionHysteriaImmutableAndPublishedChoices(t *testing.T) {
	builtIn, err := selectHysteriaInstall(nil, "2.12.3", "amd64")
	if err != nil || builtIn.Version != "2.12.3" || builtIn.Tag != "app/v2.12.3" || builtIn.Repository != "apernet/hysteria" ||
		builtIn.File != "hysteria-linux-amd64" || !digestRE.MatchString(builtIn.SHA256) ||
		builtIn.URL != "https://github.com/apernet/hysteria/releases/download/app%2Fv2.12.3/hysteria-linux-amd64" {
		t.Fatalf("invalid built-in selection: %v", err)
	}
	row := sqlcgen.HysteriaReleasesRow{
		Label: "alternate", Version: "2.12.3", Origin: "custom", Published: true,
		Manifest: []byte(`[{"arch":"amd64","file":"hy","sha256":"` + strings.Repeat("a", 64) + `","verified":true,"url":"https://github.com/o/r/releases/download/v2.12.3/hy"}]`),
	}
	byVersion, err := selectHysteriaInstall([]sqlcgen.HysteriaReleasesRow{row}, "2.12.3", "amd64")
	if err != nil || byVersion != builtIn {
		t.Fatalf("custom row shadowed built-in label: %v", err)
	}
	custom, err := selectHysteriaInstall([]sqlcgen.HysteriaReleasesRow{row}, row.Label, "amd64")
	if err != nil || custom.File != "hy" || custom.Tag != row.Label {
		t.Fatalf("published custom label did not resolve: %v", err)
	}
	_, err = selectHysteriaInstall([]sqlcgen.HysteriaReleasesRow{row}, row.Label, "arm64")
	var unavailable *InstallSelectionError
	if !errors.As(err, &unavailable) {
		t.Errorf("missing architecture should be a catalog refusal, got %v", err)
	}
	row.Issue = new("UPSTREAM_CHANGED")
	_, err = selectHysteriaInstall([]sqlcgen.HysteriaReleasesRow{row}, row.Label, "amd64")
	assertInstallSelectionRefused(t, err)
	row.Issue, row.Published = nil, false
	_, err = selectHysteriaInstall([]sqlcgen.HysteriaReleasesRow{row}, row.Label, "amd64")
	assertInstallSelectionRefused(t, err)
	row.Published, row.Version = true, "2.9.1"
	other := row
	other.Label = "other-source"
	_, err = selectHysteriaInstall([]sqlcgen.HysteriaReleasesRow{row, other}, row.Version, "amd64")
	assertInstallSelectionRefused(t, err)
}

func TestInstallSelectionHysteriaRejectsPublishedBuiltinLabelCollision(t *testing.T) {
	const label = "2.12.3"
	legacy := sqlcgen.HysteriaReleasesRow{
		Label: label, Version: "2.12.4", Origin: "custom", Published: true,
		Manifest: []byte(`[{"arch":"amd64","file":"hy","sha256":"` + strings.Repeat("a", 64) + `","verified":true,"url":"https://github.com/o/r/releases/download/v2.12.4/hy"}]`),
	}
	_, err := selectHysteriaInstall([]sqlcgen.HysteriaReleasesRow{legacy}, label, "amd64")
	assertInstallSelectionRefused(t, err)

	// An exact version can still identify the legacy release independently.
	selection, err := selectHysteriaInstall([]sqlcgen.HysteriaReleasesRow{legacy}, legacy.Version, "amd64")
	if err != nil || selection.Version != legacy.Version || selection.File != "hy" {
		t.Fatal("unambiguous legacy version did not resolve", err)
	}

	legacy.Version = label
	_, err = selectHysteriaInstall([]sqlcgen.HysteriaReleasesRow{legacy}, label, "amd64")
	assertInstallSelectionRefused(t, err)

	legacy.Published = false
	selection, err = selectHysteriaInstall([]sqlcgen.HysteriaReleasesRow{legacy}, label, "amd64")
	if err != nil || selection.Repository != "apernet/hysteria" {
		t.Fatal("draft hid the published built-in release", err)
	}
}

func TestInstallSelectionHysteriaCatalogOmitsAmbiguousChoice(t *testing.T) {
	const label = "2.12.3"
	legacy := sqlcgen.HysteriaReleasesRow{
		ID: uuid.New(), Label: label, Version: "2.12.4", Origin: "custom", Published: true,
		Manifest: []byte(`[{"arch":"amd64","file":"hy","sha256":"` + strings.Repeat("a", 64) + `","verified":true,"url":"https://github.com/o/r/releases/download/v2.12.4/hy"}]`),
	}
	other := legacy
	other.ID, other.Label = uuid.New(), "another-choice"
	source := sqlcgen.HysteriaSourcesRow{Recommended: new(label)}

	for _, published := range []bool{true, false} {
		legacy.Published = published
		rows := []sqlcgen.HysteriaReleasesRow{legacy, other}
		catalog, err := hyCatalog(source, rows)
		if err != nil {
			t.Fatal(err)
		}
		fields := map[string]obj{}
		for _, item := range catalog["releases"].([]obj) {
			fields[item["id"].(string)] = item
		}
		if len(fields) != 3 || fields[legacy.ID.String()]["label"] != label ||
			fields[legacy.ID.String()]["published"] != false ||
			fields["builtin-"+label]["label"] != label ||
			fields["builtin-"+label]["published"] != !published ||
			fields[other.ID.String()]["published"] != true {
			t.Errorf("catalog availability disagrees with selection (legacy published=%t)", published)
		}
		if published && (fields[legacy.ID.String()]["issue"] != "LABEL_EXISTS" || fields["builtin-"+label]["issue"] != "LABEL_EXISTS") {
			t.Error("catalog hides ambiguity diagnostics")
		}

		choices, err := hyChoices(source, rows)
		if err != nil {
			t.Fatal(err)
		}
		all := choices["releases"].([]obj)
		if len(all) != 1 || all[0]["label"] != other.Label {
			t.Errorf("expected only the unambiguous database choice (legacy published=%t)", published)
		}
		_, err = selectHysteriaInstall(rows, label, "amd64")
		if published {
			if choices["recommended"] != nil {
				t.Error("choices recommend an ambiguous label")
			}
			assertInstallSelectionRefused(t, err)
		} else if choices["recommended"] != label || err != nil {
			t.Error("draft blocked the built-in choice", err)
		}
		if _, err = selectHysteriaInstall(rows, other.Label, "amd64"); err != nil {
			t.Fatal("unrelated label is no longer selectable", err)
		}
	}
}

func assertInstallSelectionRefused(t *testing.T, err error) {
	t.Helper()
	var refusal *InstallSelectionError
	if !errors.As(err, &refusal) || refusal.Code != "RELEASE_UNAVAILABLE" {
		t.Errorf("expected RELEASE_UNAVAILABLE, got %v", err)
	}
}
