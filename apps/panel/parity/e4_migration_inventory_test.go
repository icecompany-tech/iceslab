package parity_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/exitrights"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/migrationpreview"
)

// t278CheckInventory verifies that the latest inventory projects onto the
// already reserved VPS without creating another lease or changing the primary.
// The migration preview is fed by the complete pair read from the fixture, not
// by a synthetic replacement of the durable rows.
func t278CheckInventory(t *testing.T, f productAccessOperator, x productAccessFixture, dedicatedNode uuid.UUID, assignmentB uuid.UUID, current []t276Account) {
	bSource := ""
	if err := f.pool.QueryRow(f.ctx, "SELECT source_id FROM users WHERE id=$1 AND deleted_at IS NULL", x.userB).Scan(&bSource); err != nil || bSource == "" {
		t.Fatal("read B migration source")
	}
	bIndex := -1
	aIndex := -1
	for i := range current {
		switch current[i].ExternalID {
		case bSource:
			bIndex = i
		default:
			if aIndex == -1 {
				aIndex = i
			}
		}
	}
	if bIndex < 0 || aIndex < 0 || len(current) != 2 {
		t.Fatal("migration review pair does not contain exactly A and B")
	}
	if len(current[bIndex].Leases) != 1 || current[bIndex].Leases[0].Kind != "dedicated_node" || current[bIndex].Leases[0].NodeID != dedicatedNode.String() {
		t.Fatal("migration review B lease is not the reserved dedicated node")
	}

	var assignmentVersion, leaseVersion int64
	var leaseID uuid.UUID
	if err := f.pool.QueryRow(f.ctx, `SELECT version,lease_version,lease_id
		FROM panel.product_access_assignments WHERE id=$1 AND user_id=$2 AND NOT denied AND NOT revoked`, assignmentB, x.userB).
		Scan(&assignmentVersion, &leaseVersion, &leaseID); err != nil {
		t.Fatal("read B dedicated assignment versions")
	}
	if assignmentVersion != 2 || leaseVersion != 1 || leaseID == uuid.Nil || current[bIndex].Leases[0].ID != leaseID.String() {
		t.Fatal("B dedicated assignment versions or lease identity changed")
	}

	const firstLocal, firstPublic = "10.91.0.27", "208.67.221.241"
	const secondLocal, secondPublic = "10.91.0.28", "208.67.221.242"
	first := batchRecoveryAddress{ID: exitrights.StableAddressID(dedicatedNode, "eth0", firstLocal), LocalIP: firstLocal, Interface: "eth0", PublicIP: firstPublic}
	second := batchRecoveryAddress{ID: exitrights.StableAddressID(dedicatedNode, "eth1", secondLocal), LocalIP: secondLocal, Interface: "eth1", PublicIP: secondPublic}
	saveBatchRecoveryInventory(t, f, dedicatedNode, []batchRecoveryAddress{first, second})

	var candidateID, primaryIP string
	if err := f.pool.QueryRow(f.ctx, `SELECT candidate_id,host(public_ip) FROM panel.exit_leases
		WHERE id=$1 AND resource_scope='dedicated_node' AND state='reserved'`, leaseID).
		Scan(&candidateID, &primaryIP); err != nil {
		t.Fatal("read reserved dedicated primary")
	}
	if candidateID != first.ID.String() || primaryIP != first.PublicIP {
		t.Fatal("reserved dedicated primary changed after inventory expansion")
	}

	operation := "dedicated-node:" + assignmentB.String()
	request := exitrights.Request{
		UserID: x.userB.String(), PoolID: fmt.Sprintf("%s:1:1", operation), Product: current[bIndex].Plan, Protocol: "xray",
		ACL: exitrights.ACL{PersonalProducts: map[string]bool{current[bIndex].Plan: true}, DedicatedNodeIDs: map[string]bool{dedicatedNode.String(): true}},
	}
	action := exitrights.LeaseAction{LeaseID: leaseID.String(), OperationKey: operation, Version: uint64(leaseVersion)}
	store := exitrights.NewStore(f.pool)
	addresses, err := store.DedicatedAddresses(f.ctx, action, request)
	if err != nil {
		t.Fatalf("read projected dedicated addresses: %v", err)
	}
	t278AssertAddresses(t, addresses, first.ID.String(), first.PublicIP, second.ID.String(), second.PublicIP)

	foreign := request
	foreign.UserID = x.userA.String()
	foreign.ACL = exitrights.ACL{PersonalProducts: map[string]bool{current[bIndex].Plan: true}, DedicatedNodeIDs: map[string]bool{dedicatedNode.String(): true}}
	if got, err := store.DedicatedAddresses(f.ctx, action, foreign); !errors.Is(err, exitrights.ErrNoAccess) || len(got) != 0 {
		t.Fatal("foreign A request read the reserved dedicated addresses")
	}

	before := t276DBFingerprint(t, f, []uuid.UUID{x.userA, x.userB})
	full := t276CloneAccounts(current)
	full[bIndex].Leases[0].Addresses = make([]t276Address, len(addresses))
	for i, address := range addresses {
		full[bIndex].Leases[0].Addresses[i] = t276Address{Source: address.PublicIP, Target: address.PublicIP, Keep: true}
	}
	positive := t276Preview(t, t276Batch{Schema: 1, Current: current, Desired: full})
	t276AssertNoDiagnosticLeak(t, positive, addresses[0].PublicIP, addresses[1].PublicIP)
	if positive.Blocked != 0 || positive.Changed != 1 || positive.Unchanged != 1 || positive.CurrentDigest == "" || positive.DesiredDigest == "" || positive.CurrentDigest == positive.DesiredDigest {
		t.Fatal("adding the second dedicated address was not one positive migration delta")
	}

	reordered := t276CloneAccounts(full)
	reordered[0], reordered[1] = reordered[1], reordered[0]
	reorderedB := 1 - bIndex
	slices.Reverse(reordered[reorderedB].Leases[0].Addresses)
	replay := t276Preview(t, t276Batch{Schema: 1, Current: full, Desired: reordered})
	t276AssertNoDiagnosticLeak(t, replay, addresses[0].PublicIP, addresses[1].PublicIP)
	if replay.Blocked != 0 || replay.Changed != 0 || replay.Created != 0 || replay.Unchanged != 2 || replay.CurrentDigest != positive.DesiredDigest || replay.DesiredDigest != positive.DesiredDigest {
		t.Fatal("reordered dedicated inventory replay changed the digest")
	}

	removed := t276CloneAccounts(full)
	removed[bIndex].Leases[0].Addresses = removed[bIndex].Leases[0].Addresses[:1]
	removedReport := t276Preview(t, t276Batch{Schema: 1, Current: full, Desired: removed})
	t276AssertNoDiagnosticLeak(t, removedReport, addresses[0].PublicIP, addresses[1].PublicIP)
	t278AssertOnlyIssue(t, removedReport, "SOURCE_IP_MISSING", 1)

	conflict := t276CloneAccounts(full)
	conflict[aIndex].Leases = append(conflict[aIndex].Leases, t276Lease{
		ID: uuid.NewString(), Kind: "ip", NodeID: uuid.NewString(), Until: conflict[aIndex].Leases[0].Until, Status: "active",
		Addresses: []t276Address{{Source: "9.9.9.9", Target: addresses[1].PublicIP, Keep: false, Approved: true}},
	})
	conflictReport := t276Preview(t, t276Batch{Schema: 1, Current: full, Desired: conflict})
	t276AssertNoDiagnosticLeak(t, conflictReport, "9.9.9.9", addresses[0].PublicIP, addresses[1].PublicIP)
	t278AssertOnlyIssue(t, conflictReport, "IP_CONFLICT", 2)

	if got := t276DBFingerprint(t, f, []uuid.UUID{x.userA, x.userB}); got != before {
		t.Fatal("inventory address projection or migration preview changed durable lease rows")
	}
}

func t278AssertFreshEmpty(t *testing.T, f productAccessOperator, tokenB string) {
	t.Helper()
	t27AwaitFreshSubscription(t, f)
	status, raw := rawSubscription(t, f, tokenB)
	if status != http.StatusOK || strings.TrimSpace(raw) != "" {
		t.Fatal("fresh subscription did not return an empty B snapshot")
	}
}

func t27AwaitFreshSubscription(t *testing.T, f productAccessOperator) {
	t.Helper()
	if !f.sub.RequireProductAccess {
		t.Fatal("migration freshness barrier requires product-aware subscription")
	}
	after := time.Now().UTC()
	ctx, cancel := context.WithTimeout(f.ctx, 55*time.Second)
	defer cancel()
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()
	for {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+f.sub.Listen+"/-/live", nil)
		if err != nil {
			t.Fatal("build subscription freshness request")
		}
		resp, err := f.client.Do(req)
		fresh := false
		if err == nil {
			var live struct {
				Status    string `json:"status"`
				Snapshot  string `json:"snapshot"`
				CheckedAt string `json:"checkedAt"`
				ExpiresAt string `json:"expiresAt"`
				Alarm     string `json:"alarm"`
			}
			decodeErr := json.NewDecoder(resp.Body).Decode(&live)
			_ = resp.Body.Close()
			checkedAt, checkedErr := time.Parse(time.RFC3339Nano, live.CheckedAt)
			expiresAt, expiresErr := time.Parse(time.RFC3339Nano, live.ExpiresAt)
			now := time.Now().UTC()
			// Two 25s snapshot holds require a 55s bound.
			fresh = resp.StatusCode == http.StatusOK && decodeErr == nil && live.Status == "ok" &&
				live.Snapshot != "" && live.Alarm == "" && checkedErr == nil && checkedAt.After(after) &&
				expiresErr == nil && !checkedAt.After(now) && expiresAt.After(now)
		}
		if fresh {
			break
		}
		select {
		case <-ticker.C:
		case <-ctx.Done():
			t.Fatal("subscription snapshot did not become fresh after the database check")
		}
	}
}

func t278AssertAddresses(t *testing.T, got []exitrights.DedicatedAddress, firstID, firstIP, secondID, secondIP string) {
	if len(got) != 2 || got[0].ID != firstID || got[0].PublicIP != firstIP || !got[0].Primary || got[1].ID != secondID || got[1].PublicIP != secondIP || got[1].Primary {
		t.Fatal("dedicated inventory did not preserve the primary and add exactly one secondary")
	}
}

func t278AssertOnlyIssue(t *testing.T, report migrationpreview.Report, issue string, wantRows int) {
	if report.Blocked != wantRows || len(report.Rows) != 2 || report.CurrentDigest != "" || report.DesiredDigest != "" {
		t.Fatal("migration inventory conflict report has unexpected shape")
	}
	seen := 0
	for _, row := range report.Rows {
		if len(row.Issues) == 1 && row.Issues[0] == issue {
			seen++
			continue
		}
		if len(row.Issues) != 0 {
			t.Fatal("migration inventory report carried an unexpected issue")
		}
	}
	if seen != wantRows {
		t.Fatal("migration inventory report did not carry the exact expected issue")
	}
}
