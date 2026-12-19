package parity_test

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/uuid"
)

type p1ContractRow struct {
	Method       string `json:"method"`
	Route        string `json:"route"`
	Auth         string `json:"auth"`
	Status       int    `json:"status"`
	Error        string `json:"error"`
	Effect       string `json:"effect"`
	Verification string `json:"verification"`
}

type nativeEffectSnapshot struct {
	profiles  int64
	revisions int64
	links     int64
	jobs      int64
}

func nativeEffectCounts(t *testing.T, f nativeOperator) nativeEffectSnapshot {
	t.Helper()
	var snapshot nativeEffectSnapshot
	err := f.pool.QueryRow(f.ctx, `
		SELECT
			(SELECT count(*) FROM profiles),
			(SELECT count(*) FROM profile_revisions),
			(SELECT count(*) FROM group_profiles),
			(SELECT count(*) FROM panel.river_job)`).Scan(
		&snapshot.profiles, &snapshot.revisions, &snapshot.links, &snapshot.jobs)
	if err != nil {
		t.Fatalf("read native effect counts: %v", err)
	}
	return snapshot
}

func assertNativeNoEffect(t *testing.T, f nativeOperator, label string, call func() (int, map[string]any)) (int, map[string]any) {
	t.Helper()
	before := nativeEffectCounts(t, f)
	code, body := call()
	after := nativeEffectCounts(t, f)
	if before != after {
		t.Fatalf("%s changed persistent effects: before=%+v after=%+v", label, before, after)
	}
	return code, body
}

func loadP1ContractMatrix(t *testing.T) []p1ContractRow {
	t.Helper()
	path, err := filepath.Abs("p1_contract_matrix.golden.json")
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var rows []p1ContractRow
	if err := json.Unmarshal(raw, &rows); err != nil {
		t.Fatal(err)
	}
	return rows
}

func TestP1ContractMatrixGolden(t *testing.T) {
	rows := loadP1ContractMatrix(t)
	seen := make(map[string]bool, len(rows))
	statuses := map[int]bool{}
	for _, row := range rows {
		key := strings.Join([]string{row.Method, row.Route, row.Auth, string(rune(row.Status))}, " ")
		if seen[key] {
			t.Fatalf("duplicate P1 contract row %q", key)
		}
		seen[key] = true
		if row.Method == "" || row.Route == "" || row.Auth == "" || row.Effect == "" || row.Verification == "" {
			t.Fatalf("incomplete P1 contract row: %+v", row)
		}
		if row.Status < 200 || row.Status > 599 {
			t.Fatalf("invalid status in P1 contract row: %+v", row)
		}
		statuses[row.Status] = true
	}
	for _, want := range []int{200, 201, 400, 401, 403, 404, 409, 500} {
		if !statuses[want] {
			t.Fatalf("P1 matrix does not cover HTTP %d", want)
		}
	}

	golden, err := os.ReadFile("p1_contract_matrix.golden.json")
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := json.MarshalIndent(rows, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	encoded = append(encoded, '\n')
	if !bytes.Equal(encoded, golden) {
		t.Fatalf("P1 contract matrix is not canonical golden JSON")
	}
}

func TestNativeP1ProfileContract(t *testing.T) {
	withNativeOperator(t, func(f nativeOperator) {
		if code, body := assertNativeNoEffect(t, f, "anonymous auth/me", func() (int, map[string]any) {
			return f.call("GET", "/api/auth/me", "", "")
		}); code != 401 || body["error"] != "UNAUTHORIZED" {
			t.Fatalf("anonymous auth/me: status=%d body=%v", code, body)
		}

		reader := f.token(`["profiles:read"]`, nil)
		writer := f.token(`["profiles:write"]`, nil)
		profileName := "p1-profile-" + uuid.NewString()[:8]
		create := `{"name":"` + profileName + `","protocol":"xray","config":{"network":"raw","security":"none","subprotocol":"vless"}}`

		if code, body := assertNativeNoEffect(t, f, "anonymous profile create", func() (int, map[string]any) {
			return f.call("POST", "/api/profiles", "", create)
		}); code != 401 || body["error"] != "UNAUTHORIZED" {
			t.Fatalf("anonymous profile create: status=%d body=%v", code, body)
		}
		if code, body := assertNativeNoEffect(t, f, "read token profile create", func() (int, map[string]any) {
			return f.call("POST", "/api/profiles", reader, create)
		}); code != 403 {
			t.Fatalf("read token profile create: status=%d body=%v", code, body)
		}
		if code, body := assertNativeNoEffect(t, f, "invalid profile create", func() (int, map[string]any) {
			return f.call("POST", "/api/profiles", writer, `{}`)
		}); code != 400 || body["error"] != "VALIDATION_ERROR" {
			t.Fatalf("invalid profile create: status=%d body=%v", code, body)
		}

		code, body := f.call("POST", "/api/profiles", writer, create)
		if code != 201 {
			t.Fatalf("profile create: status=%d body=%v", code, body)
		}
		id, ok := body["id"].(string)
		if !ok || id == "" {
			t.Fatalf("profile create did not return id: %v", body)
		}
		f.cleanup(func() {
			f.exec("DELETE FROM panel.river_job WHERE args->>'profileId'=$1", id)
			f.exec("DELETE FROM group_profiles WHERE profile_id=$1", id)
			f.exec("DELETE FROM profile_revisions WHERE profile_id=$1", id)
			f.exec("DELETE FROM profiles WHERE id=$1", id)
		})

		if code, body := assertNativeNoEffect(t, f, "duplicate profile create", func() (int, map[string]any) {
			return f.call("POST", "/api/profiles", writer, create)
		}); code != 409 || body["error"] != "CONFLICT" {
			t.Fatalf("duplicate profile create: status=%d body=%v", code, body)
		}
		if code, body := assertNativeNoEffect(t, f, "missing profile read", func() (int, map[string]any) {
			return f.call("GET", "/api/profiles/"+uuid.NewString(), reader, "")
		}); code != 404 || body["error"] != "NOT_FOUND" {
			t.Fatalf("missing profile read: status=%d body=%v", code, body)
		}

		var revisions, links int
		if err := f.pool.QueryRow(f.ctx, "SELECT (SELECT count(*) FROM profile_revisions WHERE profile_id=$1),(SELECT count(*) FROM group_profiles WHERE profile_id=$1)", id).Scan(&revisions, &links); err != nil {
			t.Fatal("read profile effects", err)
		}
		if revisions != 1 || links != 1 {
			t.Fatalf("profile effects=%d revisions/%d links, want 1/1", revisions, links)
		}
	})
}
