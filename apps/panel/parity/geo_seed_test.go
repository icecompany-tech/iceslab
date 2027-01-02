package parity_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
)

// seedMinimalVerifiedGeoFixtures inserts two independent, already-verified
// sets for parity tests. The helper is intentionally strict about its
// disposable database so cleanup cannot touch an operator or shared fixture.
// Signature: (testing.TB, *pgxpool.Pool) (geositeID, geoipID uuid.UUID, cleanup func()).
func seedMinimalVerifiedGeoFixtures(t testing.TB, pool *pgxpool.Pool) (uuid.UUID, uuid.UUID, func()) {
	t.Helper()
	ctx := context.Background()
	var safe bool
	if err := pool.QueryRow(ctx, `
		SELECT current_database() = 'iceslab_cascade_apply_test'
		   AND NOT EXISTS (SELECT 1 FROM geo_sets)
	`).Scan(&safe); err != nil {
		t.Fatalf("geo seed database guard: %v", err)
	}
	if !safe {
		t.Fatal("refusing geo seed: expected empty iceslab_cascade_apply_test")
	}

	return seedVerifiedGeoRows(t, pool)
}

// Both callers check their own named disposable database before this step.
func seedVerifiedGeoRows(t testing.TB, pool *pgxpool.Pool) (uuid.UUID, uuid.UUID, func()) {
	t.Helper()
	ctx := context.Background()
	type fixture struct {
		id, version           uuid.UUID
		name, kind, sourceTag string
		blob                  []byte
		tags                  any
	}
	fixtures := []fixture{
		{id: uuid.New(), version: uuid.New(), name: "geosite", kind: "geosite", blob: minimalGeoSiteDat(), tags: []map[string]any{
			{"name": "google", "entries": 1, "attrs": []string{}},
			{"name": "category-ads-all", "entries": 1, "attrs": []string{}},
		}},
		{id: uuid.New(), version: uuid.New(), name: "geoip", kind: "geoip", sourceTag: "202609050329", blob: minimalGeoIPDat(), tags: []map[string]any{{"name": "private", "entries": 1}}},
	}
	fixtures[0].sourceTag = "20260922112956"
	cleanup := func() {
		cleanupCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		for _, f := range fixtures {
			if _, err := pool.Exec(cleanupCtx, `DELETE FROM geo_sets WHERE id=$1`, f.id); err != nil {
				t.Errorf("delete geo fixture %s: %v", f.name, err)
			}
			sum := sha256.Sum256(f.blob)
			sha := hex.EncodeToString(sum[:])
			if _, err := pool.Exec(cleanupCtx, `DELETE FROM geo_blobs WHERE sha256=$1 AND NOT EXISTS (SELECT 1 FROM geo_set_versions WHERE sha256=$1)`, sha); err != nil {
				t.Errorf("delete geo blob %s: %v", f.name, err)
			}
			var sets, versions, pins, orphanBlobs int
			if err := pool.QueryRow(cleanupCtx, `
				SELECT
					(SELECT count(*) FROM geo_sets WHERE id=$1),
					(SELECT count(*) FROM geo_set_versions WHERE geo_set_id=$1),
					(SELECT count(*) FROM node_geo_pins WHERE geo_set_id=$1),
					(SELECT count(*) FROM geo_blobs WHERE sha256=$2
						AND NOT EXISTS (SELECT 1 FROM geo_set_versions WHERE sha256=$2))`, f.id, sha).Scan(&sets, &versions, &pins, &orphanBlobs); err != nil {
				t.Errorf("verify geo fixture cleanup %s: %v", f.name, err)
				continue
			}
			if sets != 0 || versions != 0 || pins != 0 || orphanBlobs != 0 {
				t.Errorf("geo fixture residue %s: sets=%d versions=%d pins=%d orphan_blobs=%d", f.name, sets, versions, pins, orphanBlobs)
			}
		}
	}
	for _, f := range fixtures {
		sum := sha256.Sum256(f.blob)
		sha := hex.EncodeToString(sum[:])
		tags, err := json.Marshal(f.tags)
		if err != nil {
			t.Fatalf("marshal geo tags: %v", err)
		}
		if _, err = pool.Exec(ctx, `
			INSERT INTO geo_sets(id,name,kind,source_type,source_tag,format,status,checked_at,updated_at)
			VALUES($1,$2,$3,'builtin',$4,'dat','verified',now(),now())`, f.id, f.name, f.kind, f.sourceTag); err != nil {
			t.Fatalf("insert geo set %s: %v", f.name, err)
		}
		if _, err = pool.Exec(ctx, `
			INSERT INTO geo_blobs(sha256,data,size_bytes) VALUES($1,$2,$3)`, sha, f.blob, len(f.blob)); err != nil {
			t.Fatalf("insert geo blob %s: %v", f.name, err)
		}
		if _, err = pool.Exec(ctx, `
			INSERT INTO geo_set_versions(id,geo_set_id,version,sha256,size_bytes,fetched_at,tags,source_sha256)
			VALUES($1,$2,$3,$4,$5,$6,$7,$4)`, f.version, f.id, f.sourceTag, sha, len(f.blob), time.Now().UTC(), tags); err != nil {
			t.Fatalf("insert geo version %s: %v", f.name, err)
		}
		if _, err = pool.Exec(ctx, `UPDATE geo_sets SET current_version_id=$1 WHERE id=$2`, f.version, f.id); err != nil {
			t.Fatalf("set current geo version %s: %v", f.name, err)
		}
	}

	return fixtures[0].id, fixtures[1].id, cleanup
}

func minimalGeoSiteDat() []byte {
	entry := func(code string) []byte {
		domain := []byte{0x08, 0x02, 0x12, 0x05, 'a', '.', 'c', 'o', 'm'}
		entry := append([]byte{0x0a, byte(len(code))}, []byte(code)...)
		entry = append(entry, 0x12, byte(len(domain)))
		return append(entry, domain...)
	}
	first, second := entry("GOOGLE"), entry("CATEGORY-ADS-ALL")
	out := append([]byte{0x0a, byte(len(first))}, first...)
	out = append(out, 0x0a, byte(len(second)))
	return append(out, second...)
}

func minimalGeoIPDat() []byte {
	cidr := []byte{0x0a, 0x04, 10, 0, 0, 0, 0x10, 0x08}
	entry := append([]byte{0x0a, 0x07, 'P', 'R', 'I', 'V', 'A', 'T', 'E', 0x12, byte(len(cidr))}, cidr...)
	return append([]byte{0x0a, byte(len(entry))}, entry...)
}
