package migrationpreview_test

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/migrationpreview"
)

func sample() string {
	return `{"externalId":"fixture-a","plan":"base","status":"active","paidUntil":"2030-02-01T00:00:00Z","remainingBytes":1024,"resetAt":"2030-01-15T00:00:00Z","deviceLimit":3,"rights":["a","b"],"denied":["c"],"leases":[{"id":"lease-a","kind":"ip","nodeId":"exit-a","until":"2030-01-31T00:00:00Z","status":"paused","addresses":[{"sourceIp":"192.0.2.5","publicIp":"192.0.2.5","keepIp":true,"replacementApproved":false}]}]}`
}

func batch(old, newRows string) string {
	return `{"schema":1,"current":[` + old + `],"desired":[` + newRows + `]}`
}

func check(t *testing.T, old, newRows string) migrationpreview.Report {
	t.Helper()
	r, err := migrationpreview.Preview(strings.NewReader(batch(old, newRows)))
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(encoded), "fixture-a") || strings.Contains(string(encoded), "192.0.2.") {
		t.Fatal("sensitive values in report")
	}
	return r
}

func TestCreateReplayAndDelta(t *testing.T) {
	a := sample()
	b := strings.NewReplacer("fixture-a", "fixture-b", "lease-a", "lease-b", "192.0.2.5", "192.0.2.6").Replace(a)
	first := check(t, "", a+","+b)
	if first.Created != 2 || first.Blocked != 0 || len(first.DesiredDigest) != 64 {
		t.Fatalf("first: %+v", first)
	}
	replay := check(t, a+","+b, b+","+strings.Replace(a, `"a","b"`, `"b","a"`, 1))
	if replay.Unchanged != 2 || replay.Changed != 0 || replay.Created != 0 || replay.CurrentDigest != first.DesiredDigest || replay.CurrentDigest != replay.DesiredDigest {
		t.Fatalf("replay: %+v", replay)
	}
	delta := strings.NewReplacer(
		"2030-02-01", "2030-02-03", "1024", "512", "2030-01-15", "2030-01-17",
		`"deviceLimit":3`, `"deviceLimit":4`, `"a","b"`, `"a","b","d"`,
		`"c"`, `"c","e"`, `"paused"`, `"active"`,
	).Replace(a)
	update := check(t, a+","+b, b+","+delta)
	want := []string{"paidUntil", "remainingBytes", "resetAt", "deviceLimit", "rights", "denied", "leases"}
	if update.Changed != 1 || update.Unchanged != 1 || !slices.Equal(update.Rows[0].Fields, want) || update.Rows[0].ClientAction != "refresh_profile" || update.CurrentDigest == update.DesiredDigest {
		t.Fatalf("delta: %+v", update.Rows[0])
	}
	if repeat := check(t, b+","+delta, b+","+delta); repeat.Unchanged != 2 || repeat.CurrentDigest != update.DesiredDigest {
		t.Fatal("delta replay")
	}
}

func TestConflictsBlockEveryAffectedOwner(t *testing.T) {
	a := sample()
	b := strings.NewReplacer("fixture-a", "fixture-b", "lease-a", "lease-b", "192.0.2.5", "192.0.2.6").Replace(a)
	dedicated := strings.Replace(a, `"kind":"ip"`, `"kind":"dedicated_node"`, 1)
	for _, tc := range []struct{ name, old, next, issue string }{
		{"vps and ip", "", dedicated + "," + b, "NODE_CONFLICT"},
		{"one-ip VPS still held", dedicated, b, "NODE_CONFLICT"},
		{"owner change", a, strings.Replace(a, "fixture-a", "fixture-b", 1), "LEASE_OWNER_CONFLICT"},
		{"same public ip", a, strings.ReplaceAll(b, "192.0.2.6", "192.0.2.5"), "IP_CONFLICT"},
		{"mapped v4 alias", "", a + "," + strings.ReplaceAll(b, "192.0.2.6", "::ffff:192.0.2.5"), "IP_CONFLICT"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := check(t, tc.old, tc.next)
			if r.Blocked != 2 || r.DesiredDigest != "" || r.Created != 0 {
				t.Fatalf("failed open: %+v", r)
			}
			for _, row := range r.Rows {
				if row.Action != "review" || !slices.Contains(row.Issues, tc.issue) {
					t.Fatalf("missing issue: %+v", row)
				}
			}
		})
	}
}

func TestLostEntitlementsNeedReview(t *testing.T) {
	a := sample()
	dedicated := strings.Replace(a, `"ip"`, `"dedicated_node"`, 1)
	for _, tc := range []struct{ old, next, issue string }{
		{"", "", "EMPTY_BATCH"},
		{a, strings.Replace(a, `"a","b"`, `"a"`, 1), "RIGHT_REMOVED"},
		{a, strings.Replace(a, `"c"`, `"c","b"`, 1), "RIGHT_NOW_DENIED"},
		{a, strings.Replace(a, `"active"`, `"paused"`, 1), "ACCOUNT_STATUS_DOWNGRADED"},
		{a, strings.Replace(a, `"paused"`, `"disabled"`, 1), "LEASE_STATUS_DOWNGRADED"},
		{a, strings.Replace(a, `"deviceLimit":3`, `"deviceLimit":1`, 1), "DEVICE_LIMIT_REDUCED"},
		{dedicated, strings.Replace(dedicated, "exit-a", "exit-b", 1), "DEDICATED_NODE_CHANGED"},
	} {
		t.Run(tc.issue, func(t *testing.T) {
			r := check(t, tc.old, tc.next)
			if r.Blocked != 1 || r.Created+r.Changed+r.Unchanged != 0 || r.CurrentDigest != "" || r.DesiredDigest != "" ||
				len(r.Rows) != 1 || r.Rows[0].Action != "review" || !slices.Equal(r.Rows[0].Issues, []string{tc.issue}) {
				t.Fatalf("loss reported as a valid change: %+v", r)
			}
		})
	}
}

func TestRetentionAndReview(t *testing.T) {
	a := sample()
	change := strings.Replace(a, `"publicIp":"192.0.2.5"`, `"publicIp":"192.0.2.7"`, 1)
	flexible := strings.Replace(a, "true", "false", 1)
	switched := strings.Replace(change, "true", "false", 1)
	approved := strings.Replace(switched, `"replacementApproved":false`, `"replacementApproved":true`, 1)
	if r := check(t, flexible, approved); r.Changed != 1 || r.Rows[0].ClientAction != "refresh_profile" {
		t.Fatalf("agreed replacement: %+v", r)
	}
	for _, tc := range []struct{ old, next, issue string }{
		{a, change, "REQUIRED_IP_CHANGED"},
		{a, strings.Replace(a, "2030-02-01", "2029-12-31", 1), "PAID_TERM_SHORTENED"},
		{a, strings.Replace(a, "2030-01-31", "2029-12-31", 1), "LEASE_SHORTENED"},
		{a, strings.Replace(a, "2030-01-15", "2029-12-31", 1), "RESET_MOVED_BACK"},
		{a, strings.Replace(a, `"denied":["c"]`, `"denied":[]`, 1), "DENIAL_REMOVED"},
		{a, strings.Split(a, `"leases":`)[0] + `"leases":[]}`, "LEASE_MISSING"},
		{"", strings.ReplaceAll(a, "192.0.2.5", "100.64.0.1"), "INVALID_PUBLIC_IP"},
		{flexible, switched, "REPLACEMENT_NOT_APPROVED"},
		{a, approved, "RETENTION_DOWNGRADE"},
		{a, "", "CURRENT_ONLY"},
		{"", a + "," + a, "DUPLICATE_EXTERNAL_ID"},
		{a, strings.Replace(a, `"ip"`, `"dedicated_node"`, 1), "LEASE_KIND_CHANGED"},
		{a, strings.ReplaceAll(a, "192.0.2.5", "192.0.2.6"), "SOURCE_IP_MISSING"},
		{"", strings.Replace(a, "1024", "-1", 1), "INVALID_ACCOUNT"},
		{"", strings.Replace(a, "2030-02-01", "2030-02-31", 1), "INVALID_ACCOUNT"},
		{"", strings.Replace(a, `"ip"`, `"ambiguous"`, 1), "INVALID_LEASE"},
		{"", strings.ReplaceAll(a, "192.0.2.5", "10.2.2.1"), "INVALID_PUBLIC_IP"},
	} {
		if r := check(t, tc.old, tc.next); r.Blocked != 1 || !slices.Contains(r.Rows[0].Issues, tc.issue) {
			t.Fatalf("%s not blocked: %+v", tc.issue, r)
		}
	}
}

func TestStrictEnvelope(t *testing.T) {
	doc := batch("", sample())
	for _, bad := range []string{
		doc + "{}",
		strings.Replace(doc, `"schema":1`, `"schema":2`, 1),
		strings.Replace(doc, `"current":[]`, `"current":null`, 1),
		strings.Replace(doc, `"plan"`, `"PLAN"`, 1),
		strings.Replace(doc, `"status":"active"`, `"status":"disabled","status":"active"`, 1),
		strings.Replace(doc, `"keepIp":true,`, "", 1),
		strings.Replace(doc, `"keepIp":true`, `"keepIp":null`, 1),
		strings.Replace(doc, `"keepIp":true`, `"keepIp":true,"extra":1`, 1),
		strings.Replace(doc, `"deviceLimit":3`, `"deviceLimit":"3"`, 1),
	} {
		r, err := migrationpreview.Preview(strings.NewReader(bad))
		if err == nil || len(r.Rows) != 0 || strings.Contains(err.Error(), "fixture-a") {
			t.Fatal("invalid input accepted or echoed")
		}
	}
}
