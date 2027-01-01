package parity_test

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/app"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/exitrights"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/contract/productaccess"
)

func t2714LiveRegistry(t *testing.T, f productAccessOperator, x productAccessFixture, assignment uuid.UUID, lease exitrights.Lease, dir string, rows [2]t2714Account) {
	root := validateE4BridgeDir(t, dir)
	a, b := rows[0], rows[1]
	if a.User == uuid.Nil || b.User == uuid.Nil || a.User != x.userA || b.User != x.userB || a.User == b.User ||
		a.Credential == uuid.Nil || a.Credential == a.User || b.Credential == uuid.Nil || b.Credential == a.User ||
		b.Credential == a.Credential || a.Token == "" || b.Token == "" || a.Token == b.Token ||
		lease.UserID != a.User.String() || lease.State != exitrights.LeaseActive {
		t.Fatal("migration registry bridge requires distinct fixture accounts and A's active lease")
	}
	identityMarker := filepath.Join(root, "migration.identity.checked")
	if _, err := os.Lstat(identityMarker); !os.IsNotExist(err) {
		t.Fatal("unexpected migration identity marker before setup")
	}

	empty := func(raw string) bool { return strings.TrimSpace(raw) == "" }
	t275AwaitSubscription(t, f, a.Token, t2714HWID, empty)
	t275AwaitSubscription(t, f, b.Token, t2714HWID, empty)

	t2714WriteRegistryIdentity(t, filepath.Join(root, "migration.owner"), a.User)
	t2714WriteRegistryIdentity(t, filepath.Join(root, "migration.foreign"), b.Credential)

	agent := startE4DeliveryBridge(t, f, x, root)
	if err := app.ReconcilePersonalSources(f.ctx, f.pool, agent); err != nil {
		t.Fatal("migration registry mTLS delivery failed")
	}
	receipt := readE4PersonalReceipt(t, f, x)
	if receipt.Pending || receipt.AssignmentID != assignment || receipt.AssignmentVersion != 2 ||
		receipt.LeaseID.String() != lease.ID || receipt.LeaseVersion != int64(lease.Version) ||
		receipt.AddressID.String() != lease.CandidateID || receipt.BindingID != x.bindingA ||
		receipt.UserID != a.User || receipt.XrayUUID != a.Credential ||
		receipt.ExpiresAt <= time.Now().UnixMilli() || receipt.ExpiresAt > lease.ExpiresAt.UnixMilli() {
		t.Fatal("migration registry receipt does not match the reviewed owner and credential")
	}

	raw := t275AwaitSubscription(t, f, a.Token, t2714HWID, func(body string) bool {
		return t275RawHasOwner(body, a.Credential, []string{"443"})
	})
	uri := assertPublicRawVLESSBody(t, raw, a.Credential, x.bindingA)
	if strings.TrimSpace(raw) != uri {
		t.Fatal("unexpected additional migration registry profile")
	}
	t275AwaitDenied(t, f, a.Token, t2714HWID+"-foreign", "Happ/2.0", a.Credential)

	writeE4BridgeFile(t, filepath.Join(root, "client.uri"), uri)
	waitE4BridgeMarker(t, filepath.Join(root, "connected"))
	waitE4BridgeMarker(t, identityMarker)
	t275AwaitSubscription(t, f, b.Token, t2714HWID, empty)
	t2717AssertRegistryAbort(t, f, assignment, rows)
	if got := readE4PersonalReceipt(t, f, x); got != receipt {
		t.Fatal("registry abort changed the personal receipt")
	}
	t2714AssertAccounts(t, f, rows, "active")
	t27AwaitFreshSubscription(t, f)
	afterAbortA := t275Subscription(t, f, a.Token, t2714HWID, "Happ/2.0")
	if afterAbortA.status != http.StatusOK || afterAbortA.body != raw {
		t.Fatal("registry abort changed A's subscription RAW")
	}
	afterAbortB := t275Subscription(t, f, b.Token, t2714HWID, "Happ/2.0")
	if afterAbortB.status != http.StatusOK || afterAbortB.body != "" {
		t.Fatal("registry abort unexpectedly published B's subscription RAW")
	}
	writeE4BridgeMarker(t, filepath.Join(root, "migration.aborted"))
	waitE4BridgeMarker(t, filepath.Join(root, "migration.abort.checked"))

	path := "/api/product-access/assignments/" + assignment.String() + "/personal-source"
	status, body := f.request(t, true, http.MethodPut, path, map[string]any{"action": "revoke", "expectedVersion": 2}, f.origin)
	if status != http.StatusOK || mapString(body, "status") != "queued" || mapInt64(body, "version") != 3 {
		t.Fatal("migration registry personal source withdrawal was not queued")
	}
	if err := app.ReconcilePersonalSources(f.ctx, f.pool, agent); err != nil {
		t.Fatal("migration registry withdrawal over mTLS failed")
	}
	receipts, err := productaccess.ListPersonalReceipts(f.ctx, f.pool)
	if err != nil || len(receipts) != 0 {
		t.Fatal("unexpected migration registry delivery after withdrawal")
	}
	t275AwaitSubscription(t, f, a.Token, t2714HWID, empty)
	t275AwaitSubscription(t, f, b.Token, t2714HWID, empty)
	writeE4BridgeMarker(t, filepath.Join(root, "revoked"))
	waitE4BridgeMarker(t, filepath.Join(root, "done"))
	writeE4BridgeMarker(t, filepath.Join(root, "migration.checked"))
}

func t2714WriteRegistryIdentity(t *testing.T, path string, id uuid.UUID) {
	t.Helper()
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		t.Fatal("create private migration identity file")
	}
	written, writeErr := file.WriteString(id.String())
	modeErr := file.Chmod(0o600)
	closeErr := file.Close()
	if writeErr != nil || written != 36 || modeErr != nil || closeErr != nil {
		if err := os.Remove(path); err != nil {
			t.Error("clean up incomplete migration identity file")
		}
		t.Fatal("write private migration identity file")
	}
	// The runner verifies both successful files before cleaning its bridge.
}
