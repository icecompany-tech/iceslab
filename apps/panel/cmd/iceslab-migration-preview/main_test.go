package main

import (
	"bytes"
	"encoding/json"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/migrationpreview"
)

func TestLocalPreviewOnly(t *testing.T) {
	raw, err := os.ReadFile("testdata/rehearsal.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixture struct {
		Desired []json.RawMessage `json:"desired"`
	}
	if err := json.Unmarshal(raw, &fixture); err != nil || len(fixture.Desired) != 1 {
		t.Fatal("expected one account in the fixture")
	}
	account := string(fixture.Desired[0])
	lost := `{"schema":1,"current":[` + account + `],"desired":[` + strings.Replace(account, `"standard", "video"`, `"standard"`, 1) + `]}`
	for _, tc := range []struct {
		args []string
		doc  string
		code int
		want string
	}{
		{nil, `{"schema":1,"current":[],"desired":[]}`, 1, `"EMPTY_BATCH"`},
		{nil, lost, 1, `"RIGHT_REMOVED"`},
		{nil, string(raw), 0, `"wouldCreate":1`},
		{nil, strings.Replace(string(raw), "base", "", 1), 1, `"blocked":1`},
		{nil, string(raw) + "{}", 2, ""},
		{[]string{"--apply"}, string(raw), 2, ""},
	} {
		var out, diag bytes.Buffer
		got := run(tc.args, strings.NewReader(tc.doc), &out, &diag)
		if got != tc.code || !strings.Contains(out.String(), tc.want) || (got == 2) != (out.Len() == 0 && diag.Len() > 0) {
			t.Fatalf("wrong exit or output: got %d want %d", got, tc.code)
		}
	}
}

func TestMixedSnapshotRequiresReview(t *testing.T) {
	// Reorder the accounts so the issue must follow identity, not position.
	const account = `{"externalId":"owner-a","plan":"base","status":"active","paidUntil":"2030-02-01T00:00:00Z","remainingBytes":1024,"resetAt":"2030-01-15T00:00:00Z","deviceLimit":3,"rights":["grant-a"],"denied":[],"leases":[]}`
	other := strings.Replace(account, "owner-a", "owner-b", 1)
	used := strings.Replace(other, "1024", "512", 1)
	for _, tc := range []struct {
		name, next string
		code       int
	}{
		{"usage only", account, 0},
		{"lost rights", strings.Replace(account, `["grant-a"]`, "[]", 1), 1},
		{"missing rights", strings.Replace(account, `"rights":["grant-a"],`, "", 1), 2},
		{"null denials", strings.Replace(account, `"denied":[]`, `"denied":null`, 1), 2},
		{"missing leases", strings.Replace(account, `,"leases":[]`, "", 1), 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			doc := `{"schema":1,"current":[` + account + "," + other + `],"desired":[` + used + "," + tc.next + "]}"
			var out, diag bytes.Buffer
			if code := run(nil, strings.NewReader(doc), &out, &diag); code != tc.code {
				t.Fatalf("exit %d, want %d", code, tc.code)
			}
			for _, value := range []string{"owner-a", "owner-b", "grant-a"} {
				if strings.Contains(out.String(), value) || strings.Contains(diag.String(), value) {
					t.Fatal("input value exposed")
				}
			}
			if tc.code == 2 {
				if out.Len() != 0 || diag.Len() == 0 {
					t.Fatal("invalid document produced a report or lacked diagnostics")
				}
				return
			}
			var r migrationpreview.Report
			if err := json.Unmarshal(out.Bytes(), &r); err != nil || diag.Len() != 0 || len(r.Rows) != 2 || r.Changed != 1 ||
				r.Rows[1].Action != "update" || !slices.Equal(r.Rows[1].Fields, []string{"remainingBytes"}) {
				t.Fatal("missing usage delta")
			}
			if tc.code == 0 {
				if r.Blocked != 0 || r.Unchanged != 1 || r.CurrentDigest == "" || r.DesiredDigest == "" {
					t.Fatal("ordinary usage change should pass")
				}
				return
			}
			if r.Blocked != 1 || r.CurrentDigest != "" || r.DesiredDigest != "" || r.Rows[0].Action != "review" ||
				!slices.Equal(r.Rows[0].Issues, []string{"RIGHT_REMOVED"}) || !slices.Equal(r.Rows[0].Desired, []int{2}) {
				t.Fatal("missing review for the second desired row")
			}
		})
	}
}
