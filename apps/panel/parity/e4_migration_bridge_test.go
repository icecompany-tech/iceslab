package parity_test

import (
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/app"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/exitrights"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/contract/productaccess"
)

// Link the reviewed personal lease to the real mTLS delivery and the exact
// client URI consumed by the isolated Xray test. B's VPS is still reserved.
func t276RunBridge(t *testing.T, f productAccessOperator, x productAccessFixture, assignment uuid.UUID, lease exitrights.Lease, dir string) {
	root := validateE4BridgeDir(t, dir)
	var tokenA, tokenB string
	if err := f.pool.QueryRow(f.ctx, "SELECT a.subscription_token,b.subscription_token FROM users a, users b WHERE a.id=$1 AND b.id=$2",
		x.userA, x.userB).Scan(&tokenA, &tokenB); err != nil || tokenA == "" || tokenB == "" || tokenA == tokenB {
		t.Fatal("migration bridge requires separate subscription identities")
	}
	empty := func(raw string) bool { return strings.TrimSpace(raw) == "" }
	awaitRawSubscription(t, f, tokenA, empty)
	awaitRawSubscription(t, f, tokenB, empty)
	agent := startE4DeliveryBridge(t, f, x, root)
	if err := app.ReconcilePersonalSources(f.ctx, f.pool, agent); err != nil {
		t.Fatal("migration mTLS delivery failed")
	}
	receipt := readE4PersonalReceipt(t, f, x)
	if receipt.Pending || receipt.AssignmentID != assignment || receipt.AssignmentVersion != 2 ||
		receipt.LeaseID.String() != lease.ID || receipt.LeaseVersion != int64(lease.Version) ||
		receipt.AddressID.String() != lease.CandidateID || receipt.BindingID != x.bindingA ||
		receipt.XrayUUID != x.userA || receipt.ExpiresAt <= time.Now().UnixMilli() || receipt.ExpiresAt > lease.ExpiresAt.UnixMilli() {
		t.Fatal("migration receipt does not match the reviewed source")
	}
	raw := awaitRawSubscription(t, f, tokenA, func(body string) bool { return rawHasVLESSPort(body, "443") })
	uri := assertPublicRawVLESSBody(t, raw, x.userA, x.bindingA)
	if strings.TrimSpace(raw) != uri {
		t.Fatal("unexpected additional migration profile")
	}
	writeE4BridgeFile(t, filepath.Join(root, "client.uri"), uri)
	waitE4BridgeMarker(t, filepath.Join(root, "connected"))
	awaitRawSubscription(t, f, tokenB, empty)
	path := "/api/product-access/assignments/" + assignment.String() + "/personal-source"
	status, body := f.request(t, true, http.MethodPut, path, map[string]any{"action": "revoke", "expectedVersion": 2}, f.origin)
	if status != http.StatusOK || mapString(body, "status") != "queued" || mapInt64(body, "version") != 3 {
		t.Fatal("migration personal source withdrawal was not queued")
	}
	if err := app.ReconcilePersonalSources(f.ctx, f.pool, agent); err != nil {
		t.Fatal("migration withdrawal over mTLS failed")
	}
	rows, err := productaccess.ListPersonalReceipts(f.ctx, f.pool)
	if err != nil || len(rows) != 0 {
		t.Fatal("unexpected personal delivery after withdrawal")
	}
	awaitRawSubscription(t, f, tokenA, empty)
	awaitRawSubscription(t, f, tokenB, empty)
	writeE4BridgeMarker(t, filepath.Join(root, "revoked"))
	waitE4BridgeMarker(t, filepath.Join(root, "done"))
	writeE4BridgeMarker(t, filepath.Join(root, "migration.checked"))
}
