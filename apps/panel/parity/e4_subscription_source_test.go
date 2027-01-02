package parity_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
)

// TestE4SubscriptionSourcePostgres follows the real public raw subscription
// handler after an operator product grant. It keeps the private-source handoff
// in a separate helper so this test only accepts the public direct source.
func TestE4SubscriptionSourcePostgres(t *testing.T) {
	withE4SubscriptionRuntime(t, func(f productAccessOperator) {
		fixture := seedProductAccessFixture(t, f)
		f.exec("UPDATE nodes SET address='127.0.0.1' WHERE id=$1", fixture.node)
		f.exec("UPDATE hosts SET security_layer='none' WHERE binding_id = ANY($1::uuid[])", []uuid.UUID{fixture.bindingA, fixture.bindingB})
		f.exec(`UPDATE profiles p SET config=$1::jsonb
			FROM profile_node_bindings b WHERE b.profile_id=p.id AND b.id = ANY($2::uuid[])`,
			`{"subprotocol":"vless","security":"none","securityLayer":"none","flow":""}`,
			[]uuid.UUID{fixture.bindingA, fixture.bindingB})
		f.login(t)

		productID := uuid.New()
		assignmentID := uuid.New()
		f.cleanup(func() {
			ctx := context.Background()
			_, _ = f.pool.Exec(ctx, "DELETE FROM panel.product_access_assignments WHERE product_id=$1", productID)
			_, _ = f.pool.Exec(ctx, "DELETE FROM panel.product_access_bindings WHERE product_id=$1", productID)
			_, _ = f.pool.Exec(ctx, "DELETE FROM panel.product_access_products WHERE product_id=$1", productID)
		})
		status, body := f.request(t, true, http.MethodPut, "/api/product-access/products/"+productID.String(), map[string]any{
			"expectedVersion": 0,
			"bindingIds":      []string{fixture.bindingA.String()},
		}, f.origin)
		if status != http.StatusOK || mapString(body, "status") != "queued" {
			t.Fatalf("public product grant: HTTP %d (%s)", status, responseError(body))
		}
		status, body = f.request(t, true, http.MethodPut, "/api/product-access/assignments/"+assignmentID.String(), map[string]any{
			"expectedVersion": 0,
			"productId":       productID.String(),
			"userId":          fixture.userA.String(),
			"denied":          false,
			"revoked":         false,
		}, f.origin)
		if status != http.StatusOK || mapString(body, "status") != "queued" {
			t.Fatalf("public user grant: HTTP %d (%s)", status, responseError(body))
		}

		var tokenA, tokenB string
		if err := f.pool.QueryRow(f.ctx, "SELECT subscription_token FROM users WHERE id=$1", fixture.userA).Scan(&tokenA); err != nil {
			t.Fatal("read synthetic user A subscription token")
		}
		if err := f.pool.QueryRow(f.ctx, "SELECT subscription_token FROM users WHERE id=$1", fixture.userB).Scan(&tokenB); err != nil {
			t.Fatal("read synthetic user B subscription token")
		}
		rawA := awaitRawSubscription(t, f, tokenA, func(raw string) bool { return strings.Contains(raw, ":443") && strings.Contains(raw, ":444") })
		uriA := assertPublicRawVLESSBody(t, rawA, fixture.userA, fixture.bindingA)
		rawB := awaitRawSubscription(t, f, tokenB, func(raw string) bool { return strings.Contains(raw, ":444") && !strings.Contains(raw, ":443") })
		if strings.Contains(rawB, ":443") {
			t.Fatalf("user B received product A source: bytes=%d", len(rawB))
		}
		if os.Getenv("ICESLAB_E4_CADDY_BIN") != "" || os.Getenv("ICESLAB_E4_CADDY_SHA256") != "" {
			if !t.Run("legacy_edge", func(t *testing.T) { checkLegacyEdge(t, f, fixture, tokenA, tokenB) }) {
				t.FailNow()
			}
		}
		awaitAWithoutDirect := func() {
			_ = awaitRawSubscription(t, f, tokenA, func(raw string) bool {
				return !strings.Contains(raw, ":443") && rawHasVLESSPort(raw, "444")
			})
		}

		const handoffLocalIP = "10.77.0.11"
		localIP := exercisePrivateSource(t, f, fixture, productID, assignmentID, func(t *testing.T, callbackIP string) {
			if callbackIP != handoffLocalIP {
				t.Fatal("private-source callback returned an unexpected synthetic local IP")
			}
			awaitAWithoutDirect()
			writeE4HandoffAndAwaitApplied(t, uriA, fixture, callbackIP)
		})
		if localIP != handoffLocalIP {
			t.Fatal("private source helper returned an unexpected synthetic local IP")
		}
		status, body = f.request(t, true, http.MethodGet, "/api/product-access", nil, f.origin)
		if status != http.StatusOK {
			t.Fatalf("catalog after private-source revoke: HTTP %d (%s)", status, responseError(body))
		}
		if !productAccessAssignmentRevoked(body, assignmentID) {
			t.Fatal("private-source handoff did not leave the assignment revoked")
		}
		awaitAWithoutDirect()
		writeE4WithdrawMarker(t)
	})
}

func rawSubscription(t *testing.T, f productAccessOperator, token string) (int, string) {
	t.Helper()
	base := f.origin
	if f.sub.Listen != "" {
		base = "http://" + f.sub.Listen
	}
	req, err := http.NewRequestWithContext(f.ctx, http.MethodGet, base+"/sub/"+url.PathEscape(token)+"/raw", nil)
	if err != nil {
		t.Fatal("build raw subscription request")
	}
	req.Header.Set("User-Agent", "e4-product-access-fixture")
	req.Header.Set("X-Hwid", "e4-product-access-device")
	resp, err := f.client.Do(req)
	if err != nil {
		t.Fatal("request raw subscription")
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		t.Fatal("read raw subscription")
	}
	return resp.StatusCode, string(raw)
}

func awaitRawSubscription(t *testing.T, f productAccessOperator, token string, ready func(string) bool) string {
	t.Helper()
	deadline := time.Now().Add(8 * time.Second)
	last := ""
	var lastStatus int
	for time.Now().Before(deadline) {
		status, raw := rawSubscription(t, f, token)
		last, lastStatus = raw, status
		if status == http.StatusOK && ready(raw) {
			return raw
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for fresh subscription snapshot: bytes=%d status=%d a=%t b=%t", len(last), lastStatus, rawHasVLESSPort(last, "443"), rawHasVLESSPort(last, "444"))
	return last
}

func assertPublicRawVLESSBody(t *testing.T, raw string, userID, bindingID uuid.UUID) string {
	t.Helper()
	var found string
	for _, line := range strings.Split(strings.TrimSpace(raw), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		parsed, err := url.Parse(line)
		if err != nil || parsed.Scheme != "vless" {
			continue
		}
		if parsed.Hostname() != "127.0.0.1" || parsed.User == nil || parsed.User.Username() != userID.String() {
			t.Fatal("public VLESS source does not match the synthetic direct host")
		}
		if parsed.Port() == "444" {
			continue
		}
		if parsed.Port() != "443" {
			t.Fatal("public VLESS source has an unexpected port")
		}
		query := parsed.Query()
		if query.Get("type") != "raw" || query.Get("security") != "none" || query.Get("flow") != "" {
			t.Fatal("public VLESS source has unexpected transport parameters")
		}
		found = line
	}
	if found == "" {
		t.Fatalf("public raw subscription omitted the granted VLESS source: bytes=%d", len(raw))
	}
	for _, marker := range []string{"bindingId", "productId", "assignmentId", "nodeId", "localIp"} {
		if strings.Contains(raw, marker) {
			t.Fatalf("public raw subscription leaked internal field %q", marker)
		}
	}
	if strings.Contains(raw, bindingID.String()) {
		t.Fatal("public raw subscription leaked the internal binding ID")
	}
	return found
}

func rawHasVLESSPort(raw, wantPort string) bool {
	for _, line := range strings.Split(strings.TrimSpace(raw), "\n") {
		parsed, err := url.Parse(strings.TrimSpace(line))
		if err == nil && parsed.Scheme == "vless" && parsed.Hostname() == "127.0.0.1" && parsed.Port() == wantPort {
			return true
		}
	}
	return false
}

func productAccessAssignmentRevoked(body map[string]any, id uuid.UUID) bool {
	for _, row := range mapObjects(productAccessRoot(body), "assignments") {
		if mapString(row, "id") == id.String() {
			revoked, _ := row["revoked"].(bool)
			return revoked
		}
	}
	return false
}

type e4Handoff struct {
	Schema    int    `json:"schema"`
	URI       string `json:"uri"`
	BindingID string `json:"bindingId"`
	UserID    string `json:"userId"`
	LocalIP   string `json:"localIp"`
	NodeID    string `json:"nodeId"`
}

func writeE4HandoffAndAwaitApplied(t *testing.T, uri string, fixture productAccessFixture, localIP string) {
	t.Helper()
	path := os.Getenv("ICESLAB_E4_HANDOFF_FILE")
	if path == "" {
		return
	}
	parent := validateE4HandoffPath(t, path)
	tmp, err := os.CreateTemp(parent, ".e4-handoff-*")
	if err != nil {
		t.Fatal("create handoff temporary file")
	}
	tmpPath := tmp.Name()
	defer os.Remove(tmpPath)
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		t.Fatal("chmod handoff temporary file")
	}
	if err := json.NewEncoder(tmp).Encode(e4Handoff{
		Schema: 1, URI: uri, BindingID: fixture.bindingA.String(), UserID: fixture.userA.String(), LocalIP: localIP, NodeID: fixture.node.String(),
	}); err != nil {
		_ = tmp.Close()
		t.Fatal("write handoff temporary file")
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		t.Fatal("sync handoff temporary file")
	}
	if err := tmp.Close(); err != nil {
		t.Fatal("close handoff temporary file")
	}
	if err := os.Link(tmpPath, path); err != nil {
		t.Fatal("atomically publish handoff file")
	}
	if info, err := os.Lstat(path); err != nil || info.Mode()&os.ModeSymlink != 0 || info.Mode().Perm() != 0o600 {
		t.Fatal("handoff file must be a regular mode 0600 file")
	}
	applied := path + ".applied"
	deadline := time.Now().Add(30 * time.Second)
	for {
		info, err := os.Lstat(applied)
		if err == nil {
			if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() || info.Mode().Perm() != 0o600 {
				t.Fatal("applied marker must be a regular mode 0600 file")
			}
			return
		}
		if !os.IsNotExist(err) {
			t.Fatal("inspect applied marker")
		}
		if time.Now().After(deadline) {
			t.Fatal("timed out waiting for handoff applied marker")
		}
		time.Sleep(100 * time.Millisecond)
	}
}

func validateE4HandoffPath(t *testing.T, path string) string {
	t.Helper()
	if !filepath.IsAbs(path) {
		t.Fatal("ICESLAB_E4_HANDOFF_FILE must be absolute")
	}
	parent := filepath.Dir(path)
	if err := os.MkdirAll(parent, 0o700); err != nil {
		t.Fatal("create handoff directory")
	}
	parentInfo, err := os.Lstat(parent)
	if err != nil || parentInfo.Mode()&os.ModeSymlink != 0 || !parentInfo.IsDir() || parentInfo.Mode().Perm() != 0o700 {
		t.Fatal("handoff directory must be a non-symlink mode 0700 directory")
	}
	if info, err := os.Lstat(path); err == nil {
		if info.Mode()&os.ModeSymlink != 0 {
			t.Fatal("handoff file must not be a symlink")
		}
		t.Fatal("handoff file must be absent before the test")
	} else if !os.IsNotExist(err) {
		t.Fatal("inspect handoff file")
	}
	return parent
}

func writeE4WithdrawMarker(t *testing.T) {
	t.Helper()
	path := os.Getenv("ICESLAB_E4_HANDOFF_FILE")
	if path == "" {
		return
	}
	withdraw := path + ".withdraw"
	if _, err := os.Lstat(withdraw); err == nil {
		t.Fatal("withdraw marker already exists")
	} else if !os.IsNotExist(err) {
		t.Fatal("inspect withdraw marker")
	}
	if err := os.WriteFile(withdraw, []byte("withdrawn\n"), 0o600); err != nil {
		t.Fatal("write withdraw marker")
	}
	if info, err := os.Lstat(withdraw); err != nil || info.Mode()&os.ModeSymlink != 0 || info.Mode().Perm() != 0o600 {
		t.Fatal("withdraw marker must be a regular mode 0600 file")
	}
}
