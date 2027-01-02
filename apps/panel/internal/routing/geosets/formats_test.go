package geosets

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"os"
	"testing"
)

func TestSyntheticMMDBMatchesFastify(t *testing.T) {
	raw, e := os.ReadFile("testdata/synthetic.mmdb")
	if e != nil {
		t.Fatal(e)
	}
	dat, f, e := toDat(raw, "geoip", "fixture")
	if e != nil || f != "mmdb" || fmt.Sprintf("%x", sha256.Sum256(dat)) != "e06925302c09717edea547784748de532af5b244d97579d5273c1e0cdcfad468" {
		t.Fatalf("Fastify MMDB bytes differ: %v %s %x", e, f, sha256.Sum256(dat))
	}
	if _, _, e = toDat(raw, "geosite", "fixture"); e == nil {
		t.Fatal("MMDB accepted for domain set")
	}
	raw2 := []byte{10, 123}
	raw2 = append(raw2, bytes.Repeat([]byte("x"), 123)...)
	_, f, _ = toDat(raw2, "geosite", "fixture")
	if f != "dat" {
		t.Fatal("protobuf confused with JSON")
	}
}
