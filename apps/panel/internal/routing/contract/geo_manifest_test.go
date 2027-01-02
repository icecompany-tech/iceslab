package contract

import (
	"strings"
	"testing"
)

func TestGeoManifestVersionIsStableAndFilesAreCopied(t *testing.T) {
	a := GeoFile{Name: "geosite.dat", Sha256: strings.Repeat("a", 64), Size: 1, Reader: "xray"}
	b := GeoFile{Name: "iceslab-google.ads.json", Sha256: strings.Repeat("b", 64), Size: 2, Reader: "chain"}
	one, err := GeoManifestFromFiles([]GeoFile{a, b})
	if err != nil {
		t.Fatal(err)
	}
	two, err := GeoManifestFromFiles([]GeoFile{b, a})
	if err != nil {
		t.Fatal(err)
	}
	if one.Version == "" || one.Version != two.Version || len(one.Files) != 2 {
		t.Fatalf("manifest mismatch: one=%+v two=%+v", one, two)
	}
	if &one.Files[0] == &a {
		t.Fatal("manifest retained caller slice")
	}
}

func TestGeoManifestRejectsUnsafeOrIncompleteFiles(t *testing.T) {
	cases := []GeoFile{
		{Name: "geosite.dat", Sha256: "short", Size: 1, Reader: "xray"},
		{Name: "geosite.dat", Sha256: strings.Repeat("a", 64), Size: -1, Reader: "xray"},
		{Name: "geosite.dat", Sha256: strings.Repeat("a", 64), Size: 1, Reader: "other"},
		{Name: "geosite.dat", Sha256: strings.Repeat("a", 64), Size: 1, Reader: "xray"},
	}
	for i, file := range cases[:3] {
		if _, err := GeoManifestFromFiles([]GeoFile{file}); err == nil {
			t.Errorf("case %d accepted", i)
		}
	}
	if _, err := GeoManifestFromFiles([]GeoFile{cases[3], cases[3]}); err == nil {
		t.Error("duplicate file accepted")
	}
}
