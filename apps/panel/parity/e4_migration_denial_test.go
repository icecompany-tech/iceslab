package parity_test

import (
	"net/http"
	"slices"
	"testing"

	"github.com/google/uuid"
)

func t2714DenyOtherProduct(t *testing.T, f productAccessOperator, user, product uuid.UUID) func() {
	assignment := uuid.New()
	f.cleanup(func() {
		f.exec("DELETE FROM panel.product_access_assignments WHERE id=$1", assignment)
	})
	status, body := f.request(t, true, http.MethodPut, "/api/product-access/assignments/"+assignment.String(), map[string]any{
		"expectedVersion": 0,
		"productId":       product.String(),
		"userId":          user.String(),
		"denied":          true,
		"revoked":         false,
	}, f.origin)
	if status != http.StatusOK || mapString(body, "status") != "queued" || mapInt64(body, "version") != 1 {
		t.Fatalf("create denied product assignment: HTTP %d (%s)", status, responseError(body))
	}
	return func() {
		status, body := f.request(t, true, http.MethodGet, "/api/product-access", nil, f.origin)
		if status != http.StatusOK {
			t.Fatal("read denied product assignment")
		}
		var found map[string]any
		for _, row := range mapObjects(productAccessRoot(body), "assignments") {
			if mapString(row, "id") == assignment.String() {
				found = row
				break
			}
		}
		if found == nil || mapInt64(found, "version") != 1 || !mapBool(found, "denied") || mapBool(found, "revoked") || mapString(found, "userId") != user.String() || mapString(found, "productId") != product.String() {
			t.Fatal("product-access API denied assignment is not exact")
		}
		if _, ok := found["leaseVerified"]; ok {
			t.Fatal("denied product assignment unexpectedly has lease verification")
		}

		var version int64
		var denied, revoked bool
		var owner, productID uuid.UUID
		var leaseID uuid.UUID
		var leaseVersion int64
		if err := f.pool.QueryRow(f.ctx, `
			SELECT version,denied,revoked,user_id,product_id,lease_id,lease_version
			FROM panel.product_access_assignments WHERE id=$1`, assignment).
			Scan(&version, &denied, &revoked, &owner, &productID, &leaseID, &leaseVersion); err != nil {
			t.Fatal("read denied product assignment SQL")
		}
		if version != 1 || !denied || revoked || owner != user || productID != product || leaseID != uuid.Nil || leaseVersion != 0 {
			t.Fatal("denied product assignment SQL state is not exact")
		}
		var leases int
		if err := f.pool.QueryRow(f.ctx, "SELECT count(*) FROM panel.exit_leases WHERE user_id=$1 AND product=$2", user.String(), product.String()).Scan(&leases); err != nil || leases != 0 {
			t.Fatal("denied product assignment created an exit lease")
		}
	}
}

func t2714CheckDenial(t *testing.T, f productAccessOperator, rows [2]t2714Account, full []t276Account, product uuid.UUID) {
	if len(full) != 2 || !slices.Equal(full[0].Denied, []string{product.String()}) || len(full[1].Denied) != 0 || !slices.Equal(full[1].Rights, []string{product.String()}) {
		t.Fatal("migration denial projection is not isolated to user A")
	}
	beforeSQL := t276DBFingerprint(t, f, []uuid.UUID{rows[0].User, rows[1].User})
	desired := t276CloneAccounts(full)
	desired[0].Denied = []string{}
	report := t276Preview(t, t276Batch{Schema: 1, Current: full, Desired: desired})
	t276AssertBlocked(t, report, "DENIAL_REMOVED", 1)
	if len(report.Rows) != 2 {
		t.Fatal("denial preview did not return exactly two owner rows")
	}
	seenA, seenB := false, false
	for _, row := range report.Rows {
		if row == nil {
			t.Fatal("denial preview returned a nil owner row")
		}
		switch {
		case slices.Equal(row.Current, []int{1}) && slices.Equal(row.Desired, []int{1}):
			if seenA || row.Action != "review" || !slices.Equal(row.Issues, []string{"DENIAL_REMOVED"}) || !slices.Equal(row.Fields, []string{"denied"}) {
				t.Fatal("denial preview A row is not exact")
			}
			seenA = true
		case slices.Equal(row.Current, []int{2}) && slices.Equal(row.Desired, []int{2}):
			if seenB || row.Action != "unchanged" || len(row.Issues) != 0 || len(row.Fields) != 0 {
				t.Fatal("denial preview B row is not unchanged")
			}
			seenB = true
		default:
			t.Fatal("denial preview row has unexpected current/desired ownership")
		}
	}
	if !seenA || !seenB {
		t.Fatal("denial preview omitted an owner row")
	}
	if got := t276DBFingerprint(t, f, []uuid.UUID{rows[0].User, rows[1].User}); got != beforeSQL {
		t.Fatal("denial preview changed SQL state")
	}
}
