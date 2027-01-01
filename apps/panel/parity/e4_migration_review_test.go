package parity_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/exitrights"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/migrationpreview"
)

// These wire types intentionally mirror migrationpreview's closed schema.  The
// production package keeps them private so a review can only be produced by
// serializing the same complete document that an import would receive.
type t276Batch struct {
	Schema  int           `json:"schema"`
	Current []t276Account `json:"current"`
	Desired []t276Account `json:"desired"`
}

type t276Account struct {
	ExternalID     string      `json:"externalId"`
	Plan           string      `json:"plan"`
	Status         string      `json:"status"`
	PaidUntil      string      `json:"paidUntil"`
	RemainingBytes int64       `json:"remainingBytes"`
	ResetAt        string      `json:"resetAt"`
	DeviceLimit    int         `json:"deviceLimit"`
	Rights         []string    `json:"rights"`
	Denied         []string    `json:"denied"`
	Leases         []t276Lease `json:"leases"`
}

type t276Lease struct {
	ID        string        `json:"id"`
	Kind      string        `json:"kind"`
	NodeID    string        `json:"nodeId"`
	Until     string        `json:"until"`
	Status    string        `json:"status"`
	Addresses []t276Address `json:"addresses"`
}

type t276Address struct {
	Source   string `json:"sourceIp"`
	Target   string `json:"publicIp"`
	Keep     bool   `json:"keepIp"`
	Approved bool   `json:"replacementApproved"`
}

type t276Assignment struct {
	ID, Product, Lease uuid.UUID
	Expires            time.Time
}

type t276LeaseRow struct {
	ID, UserID, Product, NodeID, PublicIP string
	State, ResourceScope                  string
	Expires                               time.Time
}

const (
	t276ControlReset = "2026-01-01T12:00:00Z"
)

// t276CheckReview builds a read-only migration preview from the rows that the
// BACK PANEL fixture actually reserved.  It never calls an apply endpoint or
// mutates SQL; all usage/limit/reset values are explicit control-fixture values
// because this review does not claim an unknown metering source as authoritative.
func t276CheckReview(t *testing.T, f productAccessOperator, x productAccessFixture, personal exitrights.Lease, dedicatedNode uuid.UUID) []t276Account {
	users := []uuid.UUID{x.userA, x.userB}
	beforeSQL := t276DBFingerprint(t, f, users)
	if personal.ID == "" {
		t.Fatal("personal lease has no ID")
	}
	if personal.UserID != x.userA.String() {
		t.Fatal("personal lease is not the activated lease for user A")
	}
	if dedicatedNode == uuid.Nil {
		t.Fatal("dedicated node is nil")
	}

	aUser, aAssignment, aLease := t276ReadRows(t, f, x.userA, personal.ID, dedicatedNode, false)
	bUser, bAssignment, bLease := t276ReadRows(t, f, x.userB, "", dedicatedNode, true)
	if aLease.ID != personal.ID {
		t.Fatal("personal lease row does not match the activated lease")
	}
	if aLease.UserID != x.userA.String() {
		t.Fatal("personal exit lease row does not match user A")
	}
	if bLease.NodeID != dedicatedNode.String() {
		t.Fatal("reserved VPS lease row does not match the selected node")
	}
	if bLease.UserID != x.userB.String() {
		t.Fatal("reserved VPS lease row does not match user B and node")
	}

	if aUser.status != "active" || bUser.status != "active" {
		t.Fatal("migration owners are not active in the fixture")
	}
	current := []t276Account{
		{ExternalID: aUser.source, Plan: aAssignment.Product.String(), Status: aUser.status, PaidUntil: t276Time(aUser.expiry), RemainingBytes: 0, ResetAt: t276ControlReset, DeviceLimit: 1, Rights: []string{"product-access"}, Denied: []string{}, Leases: []t276Lease{t276WireLease(aLease, "ip", "active")}},
		{ExternalID: bUser.source, Plan: bAssignment.Product.String(), Status: bUser.status, PaidUntil: t276Time(bUser.expiry), RemainingBytes: 0, ResetAt: t276ControlReset, DeviceLimit: 1, Rights: []string{"product-access"}, Denied: []string{}, Leases: []t276Lease{t276WireLease(bLease, "dedicated_node", "paused")}},
	}

	// A longer paid term is the only positive migration delta.  Reversing the
	// export order must not change either normalized digest.
	desired := t276CloneAccounts(current)
	desired[0].PaidUntil = t276Time(aUser.expiry.Add(72 * time.Hour))
	positive := t276Preview(t, t276Batch{Schema: 1, Current: current, Desired: desired})
	t276AssertNoDiagnosticLeak(t, positive, aUser.source, bUser.source, aLease.PublicIP, bLease.PublicIP)
	if positive.Blocked != 0 {
		t.Fatal("paid-term preview unexpectedly blocked")
	}
	if positive.Changed != 1 {
		t.Fatal("paid-term preview did not update exactly one owner")
	}
	if positive.Unchanged != 1 {
		t.Fatal("paid-term preview changed the reserved owner")
	}
	if positive.CurrentDigest == "" || positive.DesiredDigest == "" {
		t.Fatal("paid-term preview omitted a digest")
	}
	if positive.CurrentDigest == positive.DesiredDigest {
		t.Fatal("paid-term preview did not change the desired digest")
	}
	reordered := t276CloneAccounts(desired)
	if len(reordered) == 2 {
		reordered[0], reordered[1] = reordered[1], reordered[0]
	}
	replay := t276Preview(t, t276Batch{Schema: 1, Current: desired, Desired: reordered})
	t276AssertNoDiagnosticLeak(t, replay, aUser.source, bUser.source, aLease.PublicIP, bLease.PublicIP)
	if replay.Blocked != 0 || replay.Created != 0 || replay.Changed != 0 || replay.Unchanged != 2 || replay.CurrentDigest != positive.DesiredDigest || replay.DesiredDigest != positive.DesiredDigest {
		t.Fatal("reordered replay changed the digest or produced a mutation")
	}

	// Keeping A's source IP while changing its public target is blocked before
	// any digest is issued; the review must not silently approve replacement.
	ipChange := t276CloneAccounts(current)
	ipChange[0].Leases[0].Addresses[0].Target = t276OtherIP(aLease.PublicIP)
	ipBlocked := t276Preview(t, t276Batch{Schema: 1, Current: current, Desired: ipChange})
	t276AssertNoDiagnosticLeak(t, ipBlocked, aUser.source, bUser.source, aLease.PublicIP, bLease.PublicIP, ipChange[0].Leases[0].Addresses[0].Target)
	t276AssertBlocked(t, ipBlocked, "REQUIRED_IP_CHANGED", 1)

	// Reusing A's purchase under B is an owner conflict.  Both affected rows
	// must be review rows, while the SQL lease/assignment rows remain untouched.
	ownerChange := t276CloneAccounts(current)
	ownerChange[1].Leases = append(ownerChange[1].Leases, ownerChange[0].Leases[0])
	ownerBlocked := t276Preview(t, t276Batch{Schema: 1, Current: current, Desired: ownerChange})
	t276AssertNoDiagnosticLeak(t, ownerBlocked, aUser.source, bUser.source, aLease.PublicIP, bLease.PublicIP)
	t276AssertBlocked(t, ownerBlocked, "LEASE_OWNER_CONFLICT", 2)

	// A distinct synthetic purchase on B's node models an attempted full-VPS
	// intrusion without also reusing B's lease ID or public address.
	nodeChange := t276CloneAccounts(current)
	intruder := nodeChange[0]
	intruder.Leases = []t276Lease{{ID: uuid.NewString(), Kind: "dedicated_node", NodeID: dedicatedNode.String(), Until: t276Time(bLease.Expires), Status: "active", Addresses: []t276Address{{Source: "192.0.2.249", Target: "192.0.2.249", Keep: true, Approved: false}}}}
	nodeChange[0].Leases = append(nodeChange[0].Leases, intruder.Leases[0])
	nodeBlocked := t276Preview(t, t276Batch{Schema: 1, Current: current, Desired: nodeChange})
	t276AssertNoDiagnosticLeak(t, nodeBlocked, aUser.source, bUser.source, aLease.PublicIP, bLease.PublicIP)
	t276AssertBlocked(t, nodeBlocked, "NODE_CONFLICT", 2)

	if got := t276DBFingerprint(t, f, users); got != beforeSQL {
		t.Fatal("migration preview changed users, assignments, or exit leases")
	}
	return current
}

type t276UserRow struct {
	source string
	status string
	expiry time.Time
}

func t276ReadRows(t *testing.T, f productAccessOperator, user uuid.UUID, leaseID string, node uuid.UUID, dedicated bool) (t276UserRow, t276Assignment, t276LeaseRow) {
	var u t276UserRow
	if err := f.pool.QueryRow(f.ctx, `SELECT COALESCE(source_id,''),status,COALESCE(expire_at,TIMESTAMPTZ '2030-01-15 12:00:00Z') FROM users WHERE id=$1 AND deleted_at IS NULL`, user).Scan(&u.source, &u.status, &u.expiry); err != nil {
		t.Fatal("read migration user row")
	}
	if u.source == "" {
		t.Fatal("migration user row has no source_id")
	}
	var a t276Assignment
	q := `SELECT id,product_id,lease_id,expires_at FROM panel.product_access_assignments WHERE user_id=$1 AND denied=false AND revoked=false AND lease_id <> '00000000-0000-0000-0000-000000000000' ORDER BY updated_at DESC,id`
	countQ := `SELECT count(*) FROM panel.product_access_assignments WHERE user_id=$1 AND denied=false AND revoked=false AND lease_id <> '00000000-0000-0000-0000-000000000000'`
	args := []any{user}
	if leaseID != "" {
		q = `SELECT id,product_id,lease_id,expires_at FROM panel.product_access_assignments WHERE user_id=$1 AND lease_id=$2 AND denied=false AND revoked=false ORDER BY updated_at DESC,id`
		countQ = `SELECT count(*) FROM panel.product_access_assignments WHERE user_id=$1 AND lease_id=$2 AND denied=false AND revoked=false`
		args = append(args, leaseID)
	}
	var assignmentCount int
	if err := f.pool.QueryRow(f.ctx, countQ, args...).Scan(&assignmentCount); err != nil {
		t.Fatal("count migration assignment rows")
	}
	if assignmentCount != 1 {
		t.Fatal("migration fixture must have exactly one current assignment row")
	}
	if err := f.pool.QueryRow(f.ctx, q, args...).Scan(&a.ID, &a.Product, &a.Lease, &a.Expires); err != nil {
		t.Fatal("read migration assignment row")
	}
	var l t276LeaseRow
	if dedicated {
		var leaseCount int
		if err := f.pool.QueryRow(f.ctx, `SELECT count(*) FROM panel.exit_leases WHERE user_id=$1 AND node_id=$2 AND resource_scope='dedicated_node' AND state <> 'released'`, user.String(), node.String()).Scan(&leaseCount); err != nil {
			t.Fatal("count reserved VPS lease rows")
		}
		if leaseCount != 1 {
			t.Fatal("migration fixture must have exactly one reserved VPS lease row")
		}
		if err := f.pool.QueryRow(f.ctx, `SELECT id::text,user_id,product,node_id,host(public_ip),state,resource_scope,expires_at FROM panel.exit_leases WHERE user_id=$1 AND node_id=$2 AND resource_scope='dedicated_node' AND state <> 'released' ORDER BY updated_at DESC,id`, user.String(), node.String()).Scan(&l.ID, &l.UserID, &l.Product, &l.NodeID, &l.PublicIP, &l.State, &l.ResourceScope, &l.Expires); err != nil {
			t.Fatal("read reserved VPS lease row")
		}
	} else if err := f.pool.QueryRow(f.ctx, `SELECT id::text,user_id,product,node_id,host(public_ip),state,resource_scope,expires_at FROM panel.exit_leases WHERE id=$1`, leaseID).Scan(&l.ID, &l.UserID, &l.Product, &l.NodeID, &l.PublicIP, &l.State, &l.ResourceScope, &l.Expires); err != nil {
		t.Fatal("read personal lease row")
	}
	if a.Lease != uuid.MustParse(l.ID) {
		t.Fatal("assignment and exit lease rows disagree")
	}
	return u, a, l
}

func t276WireLease(l t276LeaseRow, kind, status string) t276Lease {
	until := l.Expires.UTC().Truncate(time.Second)
	return t276Lease{ID: l.ID, Kind: kind, NodeID: l.NodeID, Until: until.Format(time.RFC3339), Status: status, Addresses: []t276Address{{Source: l.PublicIP, Target: l.PublicIP, Keep: true, Approved: false}}}
}

func t276Preview(t *testing.T, b t276Batch) migrationpreview.Report {
	raw, err := json.Marshal(b)
	if err != nil {
		t.Fatal("marshal migration preview")
	}
	report, err := migrationpreview.Preview(bytes.NewReader(raw))
	if err != nil {
		t.Fatal("migration preview rejected the synthetic document")
	}
	return report
}

func t276AssertBlocked(t *testing.T, report migrationpreview.Report, issue string, blocked int) {
	if report.Blocked != blocked || report.CurrentDigest != "" || report.DesiredDigest != "" || len(report.Rows) != 2 {
		t.Fatalf("blocked review did not preserve expected rows without digests: blocked=%d rows=%d", report.Blocked, len(report.Rows))
	}
	seen := 0
	for _, row := range report.Rows {
		if row.Action == "review" {
			hasIssue := false
			for _, got := range row.Issues {
				if got == issue {
					hasIssue = true
				}
				if got == "INVALID_ACCOUNT" || got == "INVALID_LEASE" {
					t.Fatal("blocked review used malformed synthetic data")
				}
			}
			if !hasIssue {
				t.Fatal("a review row did not carry the expected blocking issue")
			}
			seen++
		} else if blocked == 1 && (row.Action != "unchanged" || len(row.Issues) != 0) {
			t.Fatal("unaffected owner changed during a single-row review")
		}
		for _, leaked := range append(append([]string{}, row.Issues...), row.Fields...) {
			if leaked == "192.0.2.249" || leaked == "192.0.2.250" {
				t.Fatal("migration diagnostics leaked synthetic identity data")
			}
		}
	}
	if seen != blocked {
		t.Fatal("blocked review did not mark exactly the affected owners")
	}
}

func t276AssertNoDiagnosticLeak(t *testing.T, report migrationpreview.Report, forbidden ...string) {
	raw, err := json.Marshal(report)
	if err != nil {
		t.Fatal("marshal migration report")
	}
	for _, value := range forbidden {
		if value != "" && bytes.Contains(raw, []byte(value)) {
			t.Fatal("migration diagnostics leaked source identity or address")
		}
	}
}

func t276CloneAccounts(in []t276Account) []t276Account {
	out := make([]t276Account, len(in))
	for i, a := range in {
		out[i] = a
		out[i].Rights = append([]string{}, a.Rights...)
		out[i].Denied = append([]string{}, a.Denied...)
		out[i].Leases = append([]t276Lease{}, a.Leases...)
		for j := range out[i].Leases {
			out[i].Leases[j].Addresses = append([]t276Address{}, a.Leases[j].Addresses...)
		}
	}
	return out
}

func t276Time(v time.Time) string {
	if v.IsZero() {
		return "2030-01-15T12:00:00Z"
	}
	return v.UTC().Truncate(time.Second).Format(time.RFC3339)
}

func t276OtherIP(ip string) string {
	parsed := net.ParseIP(ip)
	if parsed == nil || parsed.To4() == nil {
		return "192.0.2.250"
	}
	b := parsed.To4()
	return fmt.Sprintf("%d.%d.%d.%d", b[0], b[1], b[2], (int(b[3])+1)%254)
}

func t276DBFingerprint(t *testing.T, f productAccessOperator, users []uuid.UUID) string {
	ids := []string{users[0].String(), users[1].String()}
	var fingerprint string
	err := f.pool.QueryRow(f.ctx, `SELECT md5(
		COALESCE((SELECT string_agg(row_to_json(q)::text,'|' ORDER BY q.id) FROM (SELECT id,source_id,status,expire_at,deleted_at FROM users WHERE id=ANY($1::uuid[])) q),'') || '|' ||
		COALESCE((SELECT string_agg(row_to_json(q)::text,'|' ORDER BY q.id) FROM (SELECT id,product_id,user_id,squad_id,version,denied,revoked,lease_id,lease_version,expires_at FROM panel.product_access_assignments WHERE user_id=ANY($1::uuid[])) q),'') || '|' ||
		COALESCE((SELECT string_agg(row_to_json(q)::text,'|' ORDER BY q.id) FROM (SELECT id,user_id,product,node_id,host(public_ip),state,resource_scope,expires_at FROM panel.exit_leases WHERE user_id=ANY($2::text[])) q),'')
	)`, users, ids).Scan(&fingerprint)
	if err != nil {
		t.Fatal("fingerprint migration rows")
	}
	return fingerprint
}
