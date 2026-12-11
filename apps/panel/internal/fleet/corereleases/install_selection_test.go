package corereleases

import (
	"testing"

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

