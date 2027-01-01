package parity_test

import (
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/migrationpreview"
)

// t2714ReadRegistry is deliberately independent of t276CheckReview. It reads
// the two complete owners, usage and entitlement rows, then projects every
// claimed address (including the second dedicated address) into the closed
// migration schema.
func t2714ReadRegistry(t *testing.T, f productAccessOperator, rows [2]t2714Account) []t276Account {
	out := make([]t276Account, 0, len(rows))
	for index, row := range rows {
		var source, status string
		var expiry time.Time
		var limit *int64
		var credential uuid.UUID
		var token string
		var used, lifetime int64
		var reset *time.Time
		var deviceLimit int
		if err := f.pool.QueryRow(f.ctx, `SELECT u.source_id,u.status,u.expire_at,u.traffic_limit_bytes,u.xray_uuid,
			u.subscription_token,COALESCE(t.used_traffic_bytes,0),COALESCE(t.lifetime_traffic_bytes,0),
			t.last_traffic_reset_at,COALESCE(u.hwid_device_limit,0)
			FROM users u LEFT JOIN user_traffic t ON t.user_id=u.id
			WHERE u.id=$1 AND u.deleted_at IS NULL`, row.User).
			Scan(&source, &status, &expiry, &limit, &credential, &token, &used, &lifetime, &reset, &deviceLimit); err != nil {
			t.Fatal("read migration registry user")
		}
		if source != row.Source || credential != row.Credential || token != row.Token || status != "active" || limit == nil || reset == nil || reset.IsZero() || expiry.IsZero() || *limit < used || used < 0 || lifetime < used {
			t.Fatal("migration registry user differs from the authoritative account")
		}
		var assignmentCount int
		if err := f.pool.QueryRow(f.ctx, `SELECT count(*) FROM panel.product_access_assignments
			WHERE user_id=$1 AND NOT denied AND NOT revoked AND lease_id <> '00000000-0000-0000-0000-000000000000'`, row.User).Scan(&assignmentCount); err != nil || assignmentCount != 1 {
			t.Fatal("migration registry owner does not have exactly one active assignment")
		}
		var assignmentID, productID, leaseID, nodeID uuid.UUID
		var leaseExpiry time.Time
		var leaseUser, leaseProduct, publicIP, state, scope, protocol string
		if err := f.pool.QueryRow(f.ctx, `SELECT a.id,a.product_id,a.lease_id,l.node_id,host(l.public_ip),l.state,l.resource_scope,l.expires_at,l.user_id,l.product,l.protocol
			FROM panel.product_access_assignments a JOIN panel.exit_leases l ON l.id=a.lease_id
			WHERE a.user_id=$1 AND NOT a.denied AND NOT a.revoked AND a.lease_id <> '00000000-0000-0000-0000-000000000000'
			ORDER BY a.updated_at DESC,a.id`, row.User).
			Scan(&assignmentID, &productID, &leaseID, &nodeID, &publicIP, &state, &scope, &leaseExpiry, &leaseUser, &leaseProduct, &protocol); err != nil {
			t.Fatal("read migration registry assignment")
		}
		if assignmentID == uuid.Nil || leaseID == uuid.Nil || nodeID == uuid.Nil || leaseExpiry.IsZero() || publicIP == "" || state == "" || scope == "" || leaseUser != row.User.String() || leaseProduct != productID.String() || protocol != "xray" {
			t.Fatal("migration registry assignment is incomplete")
		}
		if index == 0 && (scope != "personal" || state != "active") || index == 1 && (scope != "dedicated_node" || state != "reserved") {
			t.Fatal("migration registry lease has the wrong scope or state")
		}
		claims := make([]string, 0, 2)
		if scope == "dedicated_node" {
			claimRows, err := f.pool.Query(f.ctx, `SELECT host(public_ip) FROM panel.exit_lease_address_claims WHERE lease_id=$1 ORDER BY public_ip`, leaseID)
			if err != nil {
				t.Fatal("read migration registry address claims")
			}
			for claimRows.Next() {
				var ip string
				if err := claimRows.Scan(&ip); err != nil || ip == "" {
					claimRows.Close()
					t.Fatal("scan migration registry address claim")
				}
				claims = append(claims, ip)
			}
			if err := claimRows.Err(); err != nil {
				claimRows.Close()
				t.Fatal("read migration registry address claims")
			}
			claimRows.Close()
			if len(claims) != 2 {
				t.Fatal("dedicated migration registry did not expose both addresses")
			}
			if publicIP != "208.67.221.241" || claims[0] != "208.67.221.241" || claims[1] != "208.67.221.242" {
				t.Fatal("dedicated migration registry claims differ from the primary and secondary inventory")
			}
		} else {
			var dedicatedClaims int
			if err := f.pool.QueryRow(f.ctx, `SELECT count(*) FROM panel.exit_lease_address_claims WHERE lease_id=$1`, leaseID).Scan(&dedicatedClaims); err != nil || dedicatedClaims != 0 {
				t.Fatal("personal migration lease unexpectedly has dedicated address claims")
			}
			if publicIP != "1.1.1.1" {
				t.Fatal("personal migration lease has the wrong public address")
			}
			claims = append(claims, publicIP)
		}
		addresses := make([]t276Address, len(claims))
		for i, ip := range claims {
			addresses[i] = t276Address{Source: ip, Target: ip, Keep: true, Approved: false}
		}
		rights, denied := []string{}, []string{}
		entitlements, err := f.pool.Query(f.ctx, `SELECT product_id::text,denied FROM panel.product_access_assignments
			WHERE user_id=$1 AND NOT revoked ORDER BY product_id::text,denied`, row.User)
		if err != nil {
			t.Fatal("read migration registry entitlements")
		}
		for entitlements.Next() {
			var product string
			var isDenied bool
			if err := entitlements.Scan(&product, &isDenied); err != nil {
				entitlements.Close()
				t.Fatal("scan migration registry entitlement")
			}
			if isDenied {
				denied = append(denied, product)
			} else {
				rights = append(rights, product)
			}
		}
		if err := entitlements.Err(); err != nil {
			entitlements.Close()
			t.Fatal("read migration registry entitlements")
		}
		entitlements.Close()
		if index == 0 && len(denied) != 1 {
			t.Fatal("personal migration owner did not retain the exact denied product")
		}
		leaseStatus := "active"
		kind := "ip"
		if scope == "dedicated_node" {
			kind, leaseStatus = "dedicated_node", "paused"
		}
		out = append(out, t276Account{
			ExternalID: source, Plan: productID.String(), Status: status,
			PaidUntil: t276Time(expiry), RemainingBytes: *limit - used,
			ResetAt: t276Time(*reset), DeviceLimit: deviceLimit,
			Rights: rights, Denied: denied,
			Leases: []t276Lease{{ID: leaseID.String(), Kind: kind, NodeID: nodeID.String(), Until: t276Time(leaseExpiry), Status: leaseStatus, Addresses: addresses}},
		})
	}
	return out
}

type t2714ClaimCounts struct {
	Assignments, Leases, Claims, UniqueClaims int
}

func t2714ReadClaimCounts(t *testing.T, f productAccessOperator, rows [2]t2714Account) t2714ClaimCounts {
	var got t2714ClaimCounts
	users := []uuid.UUID{rows[0].User, rows[1].User}
	if err := f.pool.QueryRow(f.ctx, `SELECT count(*) FROM panel.product_access_assignments WHERE user_id=ANY($1::uuid[]) AND NOT denied AND NOT revoked AND lease_id <> '00000000-0000-0000-0000-000000000000'`, users).Scan(&got.Assignments); err != nil {
		t.Fatal("count migration assignments")
	}
	if err := f.pool.QueryRow(f.ctx, `SELECT count(*) FROM panel.exit_leases WHERE user_id=ANY($1::text[]) AND state <> 'released'`, []string{rows[0].User.String(), rows[1].User.String()}).Scan(&got.Leases); err != nil {
		t.Fatal("count migration leases")
	}
	if err := f.pool.QueryRow(f.ctx, `SELECT count(*),count(DISTINCT c.public_ip) FROM panel.exit_lease_address_claims c
		JOIN panel.exit_leases l ON l.id=c.lease_id WHERE l.user_id=$1 AND l.state <> 'released'`, rows[1].User.String()).Scan(&got.Claims, &got.UniqueClaims); err != nil {
		t.Fatal("count migration address claims")
	}
	if got.Assignments != 2 || got.Leases != 2 || got.Claims != 2 || got.UniqueClaims != 2 {
		t.Fatal("migration registry claims are not two unique owners with three addresses")
	}
	var totalUnique int
	if err := f.pool.QueryRow(f.ctx, `SELECT count(DISTINCT public_ip) FROM (
		SELECT l.public_ip FROM panel.exit_leases l WHERE l.id=(SELECT lease_id FROM panel.product_access_assignments WHERE user_id=$1 AND NOT denied AND NOT revoked ORDER BY updated_at DESC,id)
		UNION ALL SELECT c.public_ip FROM panel.exit_lease_address_claims c JOIN panel.exit_leases l ON l.id=c.lease_id WHERE l.user_id=$2 AND l.state <> 'released'
	) q`, rows[0].User, rows[1].User.String()).Scan(&totalUnique); err != nil || totalUnique != 3 {
		t.Fatal("migration registry did not retain three unique addresses")
	}
	return got
}

// t2714ApplyDelta exercises one rejected shortening and one explicit paid-term
// extension. Preview is read-only; the operator PUT is the sole mutation.
func t2714ApplyDelta(t *testing.T, f productAccessOperator, rows [2]t2714Account, full []t276Account) [2]t2714Account {
	if len(full) != 2 || rows[0].User == uuid.Nil || rows[1].User == uuid.Nil || rows[0].Source == rows[1].Source {
		t.Fatal("migration delta requires exactly two distinct owners")
	}
	t2714AssertAccounts(t, f, rows, "active")
	beforeFingerprint := t276DBFingerprint(t, f, []uuid.UUID{rows[0].User, rows[1].User})
	countsBefore := t2714ReadClaimCounts(t, f, rows)
	registry := t2714ReadRegistry(t, f, rows)
	identity := t276Preview(t, t276Batch{Schema: 1, Current: full, Desired: registry})
	if identity.Blocked != 0 || identity.Changed != 0 || identity.Unchanged != 2 || identity.CurrentDigest == "" || identity.CurrentDigest != identity.DesiredDigest {
		t.Fatal("registry readback differs from the complete inventory")
	}

	short := t276CloneAccounts(registry)
	short[0].PaidUntil = t276Time(rows[0].PaidUntil.Add(-24 * time.Hour))
	shortReport := t276Preview(t, t276Batch{Schema: 1, Current: registry, Desired: short})
	t276AssertBlocked(t, shortReport, "PAID_TERM_SHORTENED", 1)
	t2714AssertPreviewSymmetry(t, shortReport, true)
	if got := t276DBFingerprint(t, f, []uuid.UUID{rows[0].User, rows[1].User}); got != beforeFingerprint {
		t.Fatal("shortened-term preview changed durable rows")
	}

	desired := t276CloneAccounts(registry)
	desired[0].PaidUntil = t276Time(rows[0].PaidUntil.Add(24 * time.Hour))
	positive := t276Preview(t, t276Batch{Schema: 1, Current: registry, Desired: desired})
	if positive.Blocked != 0 || positive.Changed != 1 || positive.Unchanged != 1 || positive.CurrentDigest == "" || positive.DesiredDigest == "" || positive.CurrentDigest == positive.DesiredDigest {
		t.Fatal("paid-term extension preview was not a single-owner update")
	}
	t2714AssertPreviewSymmetry(t, positive, false)
	status, body := f.request(t, true, http.MethodPut, "/api/users/"+rows[0].User.String(), map[string]any{"expireAt": rows[0].PaidUntil.Add(24 * time.Hour).UTC().Format(time.RFC3339)}, f.origin)
	if status != http.StatusOK || !t27ParseExpiry(t, mapString(body, "expireAt")).Equal(rows[0].PaidUntil.Add(24*time.Hour).UTC()) {
		t.Fatal("paid-term extension PUT failed")
	}
	updated := rows
	updated[0].PaidUntil = rows[0].PaidUntil.Add(24 * time.Hour)
	t2714AssertAccounts(t, f, updated, "active")
	after := t2714ReadRegistry(t, f, updated)
	afterReport := t276Preview(t, t276Batch{Schema: 1, Current: after, Desired: after})
	if afterReport.Blocked != 0 || afterReport.Unchanged != 2 || afterReport.CurrentDigest != positive.DesiredDigest || afterReport.DesiredDigest != positive.DesiredDigest {
		t.Fatal("fresh registry digest does not match the applied preview")
	}
	replay := t276Preview(t, t276Batch{Schema: 1, Current: after, Desired: desired})
	if replay.Changed != 0 || replay.Created != 0 || replay.Unchanged != 2 || replay.CurrentDigest != afterReport.CurrentDigest || replay.DesiredDigest != afterReport.DesiredDigest {
		t.Fatal("replayed registry preview was not unchanged")
	}
	countsAfter := t2714ReadClaimCounts(t, f, updated)
	if countsAfter != countsBefore {
		t.Fatal("paid-term update changed assignment, lease, or address-claim counts")
	}
	if got := t276DBFingerprint(t, f, []uuid.UUID{updated[0].User, updated[1].User}); got == beforeFingerprint {
		// The user term is expected to be the only durable change; the old
		// fingerprint intentionally excludes traffic and is therefore required to
		// differ after the one operator PUT.
		t.Fatal("paid-term update did not persist")
	}
	return updated
}

func t2714AssertPreviewSymmetry(t *testing.T, report migrationpreview.Report, blocked bool) {
	if len(report.Rows) != 2 || report.Rows[0] == nil || report.Rows[1] == nil {
		t.Fatal("migration preview did not return the two owner rows")
	}
	a, b := report.Rows[0], report.Rows[1]
	if !slices.Equal(a.Current, []int{1}) || !slices.Equal(a.Desired, []int{1}) || !slices.Equal(b.Current, []int{2}) || !slices.Equal(b.Desired, []int{2}) {
		t.Fatal("migration preview row positions are not symmetric")
	}
	if blocked {
		if a.Action != "review" || !slices.Equal(a.Issues, []string{"PAID_TERM_SHORTENED"}) || !slices.Equal(a.Fields, []string{"paidUntil"}) || a.ClientAction != "" {
			t.Fatal("shortened-term review row is not isolated to PAID_TERM_SHORTENED")
		}
	} else if a.Action != "update" || !slices.Equal(a.Fields, []string{"paidUntil"}) || len(a.Issues) != 0 || a.ClientAction != "" {
		t.Fatal("paid-term update row contains an unexpected field or action")
	}
	if b.Action != "unchanged" || len(b.Issues) != 0 || len(b.Fields) != 0 || b.ClientAction != "" {
		t.Fatal("control owner changed during a single-owner migration preview")
	}
}
