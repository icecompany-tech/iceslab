package templates

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"os"
	"testing"
)

// This sentinel keeps the Go-owned catalog tied to the last reviewed shared
// source until the legacy TS generator is retired. A shared-source edit must
// update the Go catalog and this hash in the same review.
const reviewedSharedDefaultsSHA256 = "a6f840af7ed5bf3a07c2fbc4a8863c5770336d8aa4315f7fca1b1988b3137d33"

func reviewedSharedDefaultsDigest(raw []byte) string {
	raw = bytes.ReplaceAll(raw, []byte("\r\n"), []byte("\n"))
	return fmt.Sprintf("%x", sha256.Sum256(raw))
}

func TestSharedTemplateSourceHasNoUnreviewedDrift(t *testing.T) {
	raw, err := os.ReadFile("../../../../../packages/shared/src/templates.defaults.ts")
	if err != nil {
		t.Fatal(err)
	}
	got := reviewedSharedDefaultsDigest(raw)
	if got != reviewedSharedDefaultsSHA256 {
		t.Fatalf("shared templates.defaults.ts changed: got %s; review and update templates/gen/catalog.go plus the sentinel", got)
	}
}

func TestSharedTemplateSourceDigestNormalizesLineEndings(t *testing.T) {
	if got := reviewedSharedDefaultsDigest([]byte("a\r\nb\r\n")); got != reviewedSharedDefaultsDigest([]byte("a\nb\n")) {
		t.Fatal("CRLF and LF should produce the same reviewed digest")
	}
}
