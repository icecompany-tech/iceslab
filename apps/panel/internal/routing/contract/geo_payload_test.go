package contract

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"testing"

	"github.com/google/uuid"
)

// payloadGeoDat is a minimal v2fly geosite.dat containing the ADS tag and
// one plain domain.  Keeping the fixture in the contract package makes the
// payload tests independent of a database, xray binary, or downloaded lists.
func payloadGeoDat() []byte {
	domain := []byte{0x08, 0x02, 0x12, 0x05, 'a', '.', 'c', 'o', 'm'}
	entry := append([]byte{0x0a, 0x03, 'A', 'D', 'S', 0x12, byte(len(domain))}, domain...)
	return append([]byte{0x0a, byte(len(entry))}, entry...)
}

func payloadSHA(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func TestVerifiedGeoPayloadReturnsXrayDatBytes(t *testing.T) {
	blob := payloadGeoDat()
	sha := payloadSHA(blob)
	file := GeoFile{
		Name: "geosite.dat", Sha256: sha, Size: len(blob), Reader: "xray",
		SetID: uuid.New(), SetName: "geosite", SetVersion: "v1", VersionSha: sha,
	}

	got, err := verifiedGeoPayload(blob, file)
	if err != nil {
		t.Fatalf("verifiedGeoPayload: %v", err)
	}
	if !bytes.Equal(got, blob) {
		t.Fatal("xray payload differs from the verified dat bytes")
	}
}

func TestVerifiedGeoPayloadBuildsChainJSONFromTheSameDat(t *testing.T) {
	blob := payloadGeoDat()
	idx, err := ParseGeoDat(blob, "geosite")
	if err != nil {
		t.Fatal(err)
	}
	raw, found, err := idx.RuleSet(blob, "ads")
	if err != nil || !found {
		t.Fatalf("RuleSet(ads): found=%t err=%v", found, err)
	}
	sourceSHA := payloadSHA(blob)
	file := GeoFile{
		Name: ChainRuleSetFileName("geosite", "ads"), Sha256: payloadSHA(raw), Size: len(raw), Reader: "chain",
		SetID: uuid.New(), SetName: "geosite", SetVersion: "v1", VersionSha: sourceSHA,
		ChainTag: "ads", ChainKind: "geosite",
	}

	got, err := verifiedGeoPayload(blob, file)
	if err != nil {
		t.Fatalf("verifiedGeoPayload chain: %v", err)
	}
	if !bytes.Equal(got, raw) {
		t.Fatal("chain payload differs from the deterministic rule-set JSON")
	}
}

func TestVerifiedGeoPayloadRejectsBrokenSourceAndManifest(t *testing.T) {
	blob := payloadGeoDat()
	sha := payloadSHA(blob)
	valid := GeoFile{Name: "geosite.dat", Sha256: sha, Size: len(blob), Reader: "xray", VersionSha: sha}

	cases := []struct {
		name string
		blob []byte
		file GeoFile
	}{
		{"source sha mismatch", append([]byte(nil), blob[:len(blob)-1]...), valid},
		{"file sha mismatch", blob, func() GeoFile { f := valid; f.Sha256 = stringsRepeat("0", 64); return f }()},
		{"file size mismatch", blob, func() GeoFile { f := valid; f.Size++; return f }()},
		{"unknown reader", blob, func() GeoFile { f := valid; f.Reader = "other"; return f }()},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got, err := verifiedGeoPayload(tc.blob, tc.file); err == nil || got != nil {
				t.Fatalf("got payload=%v err=%v, want refusal", got != nil, err)
			}
		})
	}
}

func stringsRepeat(s string, n int) string {
	return string(bytes.Repeat([]byte(s), n))
}
