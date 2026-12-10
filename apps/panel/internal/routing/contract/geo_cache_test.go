package contract

import (
	"strconv"
	"testing"
)

func TestGeoCacheSharesAndEvictsInInsertionOrder(t *testing.T) {
	catalog := NewGeoSets(nil)
	reader := catalog.WithDB(nil)
	// A v2fly geosite file with the single tag A and no domains.
	blob := []byte{10, 3, 10, 1, 'A'}
	index, err := ParseGeoDat(blob, "geosite")
	if err != nil {
		t.Fatal(err)
	}
	file := parsedFile{index: index, blob: blob}
	for _, key := range []string{"v1", "v2", "v3", "v4"} {
		catalog.parsed.put("geosite|"+key, file)
	}
	lookup := func(version, tag string, wantFound bool) {
		t.Helper()
		got, err := reader.ruleSet(t.Context(), version, tag, "geosite")
		if err != nil || (got != nil) != wantFound {
			t.Fatalf("version %s, tag %q: found=%t, err=%v", version, tag, got != nil, err)
		}
	}
	lookup("v1", "a", true)
	lookup("v1", "missing", false)
	// Both reads above touched v1. An independent fill of the same key may race with them.
	reader.parsed.put("geosite|v1", file)
	reader.parsed.put("geosite|v5", file)
	if _, ok := catalog.parsed.get("geosite|v1"); ok {
		t.Fatal("oldest parsed file survived the fifth distinct version")
	}
	for _, key := range []string{"v2", "v3", "v4", "v5"} {
		if got, ok := catalog.parsed.get("geosite|" + key); !ok || got.index != index {
			t.Fatalf("parsed file %s unavailable after eviction", key)
		}
	}
	for i := 2; i < 512; i++ {
		lookup("v5", "absent-"+strconv.Itoa(i), false)
	}
	// Both results survive eviction of their parsed file. Hits and duplicate
	// inserts leave the first key at the head of the FIFO.
	lookup("v1", "a", true)
	lookup("v1", "missing", false)
	reader.built.put("geosite|v1|a", nil)
	lookup("v1", "a", true)
	lookup("v5", "next", false)
	if _, ok := catalog.built.get("geosite|v1|a"); ok {
		t.Fatal("oldest compiled result survived the 513th key")
	}
	if result, ok := catalog.built.get("geosite|v1|missing"); !ok || result != nil {
		t.Fatal("a missing tag was not cached as a known negative result")
	}
	lookup("v5", "last", false)
	if _, ok := catalog.built.get("geosite|v1|missing"); ok {
		t.Fatal("negative results did not follow the same eviction order")
	}
}
