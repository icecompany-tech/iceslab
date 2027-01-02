package parity_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
)

func TestE4MigrationHWIDPostgres(t *testing.T) {
	withE4SubscriptionRuntime(t, func(f productAccessOperator) {
		t275RunMigrationHWID(t, f, false)
	})
}

func t275RunMigrationHWID(t *testing.T, f productAccessOperator, restore bool) {
	x := seedProductAccessFixture(t, f)
	f.exec("UPDATE users SET enabled_protocols='[\"xray\"]' WHERE id=ANY($1::uuid[])", []uuid.UUID{x.userA, x.userB})
	f.exec("UPDATE nodes SET address='127.0.0.1' WHERE id=$1", x.node)
	f.exec("UPDATE hosts SET security_layer='none' WHERE binding_id=ANY($1::uuid[])", []uuid.UUID{x.bindingA, x.bindingB})
	f.exec(`UPDATE profiles p SET config=$1::jsonb
			FROM profile_node_bindings b WHERE b.profile_id=p.id AND b.id=ANY($2::uuid[])`,
		`{"subprotocol":"vless","security":"none","securityLayer":"none","flow":""}`,
		[]uuid.UUID{x.bindingA, x.bindingB})
	f.login(t)

	productID, assignmentID := uuid.New(), uuid.New()
	f.cleanup(func() {
		ctx := context.Background()
		_, _ = f.pool.Exec(ctx, "DELETE FROM panel.product_access_assignments WHERE product_id=$1", productID)
		_, _ = f.pool.Exec(ctx, "DELETE FROM panel.product_access_bindings WHERE product_id=$1", productID)
		_, _ = f.pool.Exec(ctx, "DELETE FROM panel.product_access_products WHERE product_id=$1", productID)
	})
	status, body := f.request(t, true, http.MethodPut, "/api/product-access/products/"+productID.String(), map[string]any{
		"expectedVersion": 0,
		"bindingIds":      []string{x.bindingA.String()},
	}, f.origin)
	if status != http.StatusOK || mapString(body, "status") != "queued" {
		t.Fatalf("create HWID migration product: HTTP %d (%s)", status, responseError(body))
	}
	status, body = f.request(t, true, http.MethodPut, "/api/product-access/assignments/"+assignmentID.String(), map[string]any{
		"expectedVersion": 0,
		"productId":       productID.String(),
		"userId":          x.userA.String(),
		"denied":          false,
		"revoked":         false,
	}, f.origin)
	if status != http.StatusOK || mapString(body, "status") != "queued" {
		t.Fatalf("assign HWID migration product: HTTP %d (%s)", status, responseError(body))
	}

	expiry := time.Date(2031, 1, 2, 3, 4, 5, 678000000, time.UTC)
	for _, user := range []uuid.UUID{x.userA, x.userB} {
		status, body = f.request(t, true, http.MethodPut, "/api/users/"+user.String(), map[string]any{
			"hwidDeviceLimit": 1,
			"expireAt":        expiry.Format(time.RFC3339Nano),
		}, f.origin)
		parsedExpiry, parseErr := time.Parse(time.RFC3339Nano, mapString(body, "expireAt"))
		if status != http.StatusOK || mapInt64(body, "hwidDeviceLimit") != 1 || parseErr != nil || !parsedExpiry.Equal(expiry) {
			t.Fatalf("set HWID limit: HTTP %d (%s)", status, responseError(body))
		}
	}

	var tokenA, tokenB string
	if err := f.pool.QueryRow(f.ctx, "SELECT subscription_token FROM users WHERE id=$1", x.userA).Scan(&tokenA); err != nil {
		t.Fatal("read user A subscription token")
	}
	if err := f.pool.QueryRow(f.ctx, "SELECT subscription_token FROM users WHERE id=$1", x.userB).Scan(&tokenB); err != nil {
		t.Fatal("read user B subscription token")
	}

	for _, user := range []uuid.UUID{x.userA, x.userB} {
		if got := t275WaitDevices(t, f, user); len(got) != 0 {
			t.Fatal("fresh HWID migration fixture already has device rows")
		}
		if got := t275ReadSQLDevices(t, f, user); len(got) != 0 {
			t.Fatal("fresh HWID migration fixture already has SQL device rows")
		}
	}

	rawA := t275AwaitSubscription(t, f, tokenA, "", func(raw string) bool {
		return rawHasVLESSPort(raw, "443") && rawHasVLESSPort(raw, "444")
	})
	t275AssertRaw(t, rawA, x.userA, []string{"443", "444"})
	rawB := t275AwaitSubscription(t, f, tokenB, "", func(raw string) bool { return rawHasVLESSPort(raw, "444") })
	t275AssertRaw(t, rawB, x.userB, []string{"444"})

	const phone, laptop = "t27-phone", "t27-laptop"
	const phoneAgent = "Happ/2.0"
	t275AwaitAllowed(t, f, tokenA, phone, phoneAgent, x.userA, []string{"443", "444"})
	phoneAAPI := t275WaitDevicesExact(t, f, x.userA, []string{phone})
	phoneASQL := t275WaitSQLDevicesExact(t, f, x.userA, []string{phone})
	phoneAID := t275DeviceID(t, phoneAAPI[0])
	if phoneASQL[0].id != phoneAID {
		t.Fatal("user A API and SQL HWID ids differ")
	}
	if got := t275WaitDevices(t, f, x.userB); len(got) != 0 {
		t.Fatal("user A HWID enrollment transferred a row to user B")
	}

	t275AwaitAllowed(t, f, tokenB, phone, phoneAgent, x.userB, []string{"444"})
	rowsA := t275WaitDevicesExact(t, f, x.userA, []string{phone})
	rowsB := t275WaitDevicesExact(t, f, x.userB, []string{phone})
	rowsASQL := t275WaitSQLDevicesExact(t, f, x.userA, []string{phone})
	rowsBSQL := t275WaitSQLDevicesExact(t, f, x.userB, []string{phone})
	if mapString(rowsA[0], "userId") != x.userA.String() || mapString(rowsB[0], "userId") != x.userB.String() ||
		mapString(rowsA[0], "id") == mapString(rowsB[0], "id") || mapString(rowsA[0], "hwid") != mapString(rowsB[0], "hwid") {
		t.Fatal("same HWID label was not isolated by owner")
	}
	if rowsASQL[0].id != phoneAID || rowsBSQL[0].id != t275DeviceID(t, rowsB[0]) || rowsASQL[0].id == rowsBSQL[0].id {
		t.Fatal("same HWID label was not isolated by SQL owner id")
	}
	if len(rowsASQL) != 1 || len(rowsBSQL) != 1 {
		t.Fatal("HWID registration did not produce exactly one SQL row per owner")
	}

	t275AwaitAllowed(t, f, tokenA, phone, phoneAgent, x.userA, []string{"443", "444"})
	if repeat := t275WaitDevicesExact(t, f, x.userA, []string{phone}); t275DeviceID(t, repeat[0]) != phoneAID {
		t.Fatal("repeating user A phone created a new API device id")
	}
	if repeat := t275WaitSQLDevicesExact(t, f, x.userA, []string{phone}); len(repeat) != 1 || repeat[0].id != phoneAID {
		t.Fatal("repeating user A phone created a new SQL device id")
	}
	t275AwaitDenied(t, f, tokenA, laptop, phoneAgent, x.userA)
	t275WaitDevicesExact(t, f, x.userA, []string{phone})
	beforeA := t275ReadUserState(t, f, x.userA)
	beforeB := t275ReadUserState(t, f, x.userB)
	var beforeCopyPool *pgxpool.Pool
	var beforeLiveState, beforeCopyState t2712HWIDCopyState
	if restore {
		var xrayA, xrayB uuid.UUID
		if err := f.pool.QueryRow(f.ctx, "SELECT xray_uuid FROM users WHERE id=$1", x.userA).Scan(&xrayA); err != nil {
			t.Fatal("read user A Xray credential")
		}
		if err := f.pool.QueryRow(f.ctx, "SELECT xray_uuid FROM users WHERE id=$1", x.userB).Scan(&xrayB); err != nil {
			t.Fatal("read user B Xray credential")
		}
		beforeLiveState = t2712AssertHWIDCopyPhase(t, f.pool, x.userA, x.userB, productID, assignmentID, x.bindingA, phone, phone, expiry, xrayA, xrayB)
		beforeCopyPool = t2712RestoreCopy(t, f, "iceslab_t27_before")
		defer beforeCopyPool.Close()
		beforeCopyState = t2712AssertHWIDCopyPhase(t, beforeCopyPool, x.userA, x.userB, productID, assignmentID, x.bindingA, phone, phone, expiry, xrayA, xrayB)
	}

	status, body = f.request(t, true, http.MethodDelete, "/api/hwid-devices/"+phoneAID.String(), nil, f.origin)
	if status != http.StatusNoContent {
		t.Fatalf("delete user A HWID: HTTP %d (%s)", status, responseError(body))
	}
	t275WaitDevicesExact(t, f, x.userA, nil)
	t275WaitSQLDevicesExact(t, f, x.userA, nil)
	if current := t275WaitDevicesExact(t, f, x.userB, []string{phone}); len(current) != 1 || t275DeviceID(t, current[0]) != t275DeviceID(t, rowsB[0]) {
		t.Fatal("user B phone API id changed immediately after user A deletion")
	}
	if current := t275WaitSQLDevicesExact(t, f, x.userB, []string{phone}); len(current) != 1 || current[0].id != rowsBSQL[0].id {
		t.Fatal("user B phone SQL id changed immediately after user A deletion")
	}

	t275AwaitAllowed(t, f, tokenA, laptop, phoneAgent, x.userA, []string{"443", "444"})
	laptopAPI := t275WaitDevicesExact(t, f, x.userA, []string{laptop})
	laptopSQL := t275WaitSQLDevicesExact(t, f, x.userA, []string{laptop})
	laptopID := t275DeviceID(t, laptopAPI[0])
	if laptopID != laptopSQL[0].id || laptopID == phoneAID {
		t.Fatal("user A laptop reused the deleted phone device id")
	}
	t275AwaitDenied(t, f, tokenA, phone, phoneAgent, x.userA)
	t275WaitDevicesExact(t, f, x.userA, []string{laptop})
	if current := t275ReadSQLDevices(t, f, x.userA); len(current) != 1 || current[0].id != laptopID || current[0].hwid != laptop {
		t.Fatal("user A SQL state retained the deleted phone after HWID_LIMIT")
	}

	t275AwaitAllowed(t, f, tokenB, phone, phoneAgent, x.userB, []string{"444"})
	if current := t275WaitDevicesExact(t, f, x.userB, []string{phone}); t275DeviceID(t, current[0]) != t275DeviceID(t, rowsB[0]) {
		t.Fatal("user B phone id changed after user A replacement")
	}
	if current := t275WaitSQLDevicesExact(t, f, x.userB, []string{phone}); len(current) != 1 || current[0].id != rowsBSQL[0].id {
		t.Fatal("user B SQL phone id changed after user A replacement")
	}
	afterA := t275ReadUserState(t, f, x.userA)
	afterB := t275ReadUserState(t, f, x.userB)
	if beforeA != afterA || beforeB != afterB {
		t.Fatal("HWID enrollment changed user status, expiry, or limit")
	}
	if restore {
		var xrayA, xrayB uuid.UUID
		if err := f.pool.QueryRow(f.ctx, "SELECT xray_uuid FROM users WHERE id=$1", x.userA).Scan(&xrayA); err != nil {
			t.Fatal("read user A Xray credential")
		}
		if err := f.pool.QueryRow(f.ctx, "SELECT xray_uuid FROM users WHERE id=$1", x.userB).Scan(&xrayB); err != nil {
			t.Fatal("read user B Xray credential")
		}
		afterLiveState := t2712AssertHWIDCopyPhase(t, f.pool, x.userA, x.userB, productID, assignmentID, x.bindingA, laptop, phone, expiry, xrayA, xrayB)
		afterCopy := t2712RestoreCopy(t, f, "iceslab_t27_after")
		defer afterCopy.Close()
		afterCopyState := t2712AssertHWIDCopyPhase(t, afterCopy, x.userA, x.userB, productID, assignmentID, x.bindingA, laptop, phone, expiry, xrayA, xrayB)
		beforeCopyStateAgain := t2712AssertHWIDCopyPhase(t, beforeCopyPool, x.userA, x.userB, productID, assignmentID, x.bindingA, phone, phone, expiry, xrayA, xrayB)
		if beforeLiveState != beforeCopyState || afterLiveState != afterCopyState || beforeCopyStateAgain != beforeCopyState {
			t.Fatal("restored HWID copies do not match their live phases")
		}
		if beforeCopyState.Accounts != afterCopyState.Accounts || beforeCopyState.Assignment != afterCopyState.Assignment || beforeCopyState.Rights != afterCopyState.Rights || beforeCopyState.DevicesB != afterCopyState.DevicesB || beforeCopyState.DevicesA == afterCopyState.DevicesA {
			t.Fatal("restored HWID copies differ outside user A device replacement")
		}

		// The first request on each isolated subscription must reject the
		// device belonging to the other phase. B keeps the same phone.
		t2713CheckRestoredSub(t, f, beforeCopyPool, x.userA, x.userB, tokenA, tokenB, phone, laptop, phone)
		t2713CheckRestoredSub(t, f, afterCopy, x.userA, x.userB, tokenA, tokenB, laptop, phone, phone)
		for _, pool := range []*pgxpool.Pool{f.pool, afterCopy} {
			if t2712AssertHWIDCopyPhase(t, pool, x.userA, x.userB, productID, assignmentID, x.bindingA, laptop, phone, expiry, xrayA, xrayB) != afterLiveState {
				t.Fatal("restored subscription traffic changed the current device roster or rights")
			}
		}
		if t2712AssertHWIDCopyPhase(t, beforeCopyPool, x.userA, x.userB, productID, assignmentID, x.bindingA, phone, phone, expiry, xrayA, xrayB) != beforeCopyState {
			t.Fatal("restored subscription traffic changed the prior device roster or rights")
		}
	}
}

type t275SubscriptionResponse struct {
	status int
	body   string
	gauge  string
}

func t275Subscription(t *testing.T, f productAccessOperator, token, hwid, agent string) t275SubscriptionResponse {
	t.Helper()
	base := "http://" + f.sub.Listen
	if f.sub.Listen == "" {
		base = f.origin
	}
	req, err := http.NewRequestWithContext(f.ctx, http.MethodGet, base+"/sub/"+url.PathEscape(token)+"/raw", nil)
	if err != nil {
		t.Fatal("build HWID subscription request")
	}
	req.Header.Set("User-Agent", agent)
	if hwid != "" {
		req.Header.Set("X-Hwid", hwid)
	}
	resp, err := f.client.Do(req)
	if err != nil {
		t.Fatal("request HWID subscription")
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		t.Fatal("read HWID subscription")
	}
	return t275SubscriptionResponse{status: resp.StatusCode, body: string(raw), gauge: resp.Header.Get("X-Hwid-Active")}
}

func t275AwaitSubscription(t *testing.T, f productAccessOperator, token, hwid string, ready func(string) bool) string {
	t.Helper()
	deadline := time.Now().Add(8 * time.Second)
	for time.Now().Before(deadline) {
		res := t275Subscription(t, f, token, hwid, "Happ/2.0")
		if res.status == http.StatusOK && ready(res.body) {
			return res.body
		}
		t275Poll(t, deadline)
	}
	t.Fatal("timed out waiting for HWID subscription snapshot")
	return ""
}

func t275AwaitAllowed(t *testing.T, f productAccessOperator, token, hwid, agent string, owner uuid.UUID, ports []string) {
	t.Helper()
	deadline := time.Now().Add(8 * time.Second)
	for time.Now().Before(deadline) {
		res := t275Subscription(t, f, token, hwid, agent)
		if res.status == http.StatusOK && res.gauge == "1/1" && t275RawHasOwner(res.body, owner, ports) {
			return
		}
		t275Poll(t, deadline)
	}
	t.Fatal("timed out waiting for allowed HWID enrollment")
}

func t275AwaitDenied(t *testing.T, f productAccessOperator, token, hwid, agent string, owner uuid.UUID) {
	res := t275Subscription(t, f, token, hwid, agent)
	if res.status == http.StatusOK {
		if t275RawHasOwner(res.body, owner, []string{"443", "444"}) {
			t.Fatal("unexpected HTTP 200 with the denied owner's credential")
		}
		t.Fatal("unexpected HTTP 200 for HWID_LIMIT refusal")
	}
	if res.status != http.StatusForbidden {
		t.Fatal("unexpected HTTP status for HWID_LIMIT refusal")
	}
	if res.gauge != "1/1" {
		t.Fatal("unexpected HWID gauge for HWID_LIMIT refusal")
	}
	if !t275HWIDLimitBody(res.body) {
		t.Fatal("unexpected response body for HWID_LIMIT refusal")
	}
}

func t275Poll(t *testing.T, deadline time.Time) {
	t.Helper()
	remaining := time.Until(deadline)
	if remaining <= 0 {
		return
	}
	timer := time.NewTimer(min(100*time.Millisecond, remaining))
	defer timer.Stop()
	select {
	case <-timer.C:
	case <-t.Context().Done():
		t.Fatal("HWID polling context ended")
	}
}

type t275UserState struct {
	status   string
	expireAt string
	limit    int64
}

func t275HWIDLimitBody(raw string) bool {
	var body struct {
		Error  string `json:"error"`
		Active int    `json:"active"`
		Limit  int    `json:"limit"`
	}
	return json.Unmarshal([]byte(raw), &body) == nil && body.Error == "HWID_LIMIT" && body.Active == 1 && body.Limit == 1
}

func t275ReadUserState(t *testing.T, f productAccessOperator, user uuid.UUID) t275UserState {
	t.Helper()
	status, body := f.request(t, true, http.MethodGet, "/api/users/"+user.String(), nil, f.origin)
	if status != http.StatusOK {
		t.Fatalf("read HWID user state: HTTP %d (%s)", status, responseError(body))
	}
	return t275UserState{status: mapString(body, "status"), expireAt: mapString(body, "expireAt"), limit: mapInt64(body, "hwidDeviceLimit")}
}

func t275WaitDevices(t *testing.T, f productAccessOperator, user uuid.UUID) []map[string]any {
	t.Helper()
	deadline := time.Now().Add(8 * time.Second)
	for time.Now().Before(deadline) {
		status, body := f.request(t, true, http.MethodGet, "/api/users/"+user.String()+"/hwid-devices", nil, f.origin)
		if status == http.StatusOK {
			return mapObjects(body, "devices")
		}
		t275Poll(t, deadline)
	}
	t.Fatal("timed out reading HWID device API")
	return nil
}

func t275WaitDevicesExact(t *testing.T, f productAccessOperator, user uuid.UUID, want []string) []map[string]any {
	t.Helper()
	deadline := time.Now().Add(8 * time.Second)
	for time.Now().Before(deadline) {
		rows := t275WaitDevices(t, f, user)
		got := make([]string, 0, len(rows))
		valid := true
		for _, row := range rows {
			if mapString(row, "userId") != user.String() {
				valid = false
			}
			got = append(got, mapString(row, "hwid"))
		}
		sort.Strings(got)
		expected := append([]string(nil), want...)
		sort.Strings(expected)
		if valid && strings.Join(got, "\x00") == strings.Join(expected, "\x00") {
			return rows
		}
		t275Poll(t, deadline)
	}
	t.Fatal("timed out waiting for exact HWID device API state")
	return nil
}

type t275SQLDevice struct {
	id   uuid.UUID
	hwid string
}

func t275ReadSQLDevices(t *testing.T, f productAccessOperator, user uuid.UUID) []t275SQLDevice {
	t.Helper()
	rows, err := f.pool.Query(f.ctx, "SELECT id,hwid FROM hwid_user_devices WHERE user_id=$1 ORDER BY hwid", user)
	if err != nil {
		t.Fatal("read HWID SQL rows")
	}
	defer rows.Close()
	var got []t275SQLDevice
	for rows.Next() {
		var id uuid.UUID
		var hwid string
		if err := rows.Scan(&id, &hwid); err != nil {
			t.Fatal("scan HWID SQL row")
		}
		got = append(got, t275SQLDevice{id: id, hwid: hwid})
	}
	if err := rows.Err(); err != nil {
		t.Fatal("iterate HWID SQL rows")
	}
	return got
}

func t275WaitSQLDevicesExact(t *testing.T, f productAccessOperator, user uuid.UUID, want []string) []t275SQLDevice {
	t.Helper()
	deadline := time.Now().Add(8 * time.Second)
	for time.Now().Before(deadline) {
		got := t275ReadSQLDevices(t, f, user)
		hwids := make([]string, 0, len(got))
		for _, row := range got {
			hwids = append(hwids, row.hwid)
		}
		sort.Strings(hwids)
		expected := append([]string(nil), want...)
		sort.Strings(expected)
		if strings.Join(hwids, "\x00") == strings.Join(expected, "\x00") {
			return got
		}
		t275Poll(t, deadline)
	}
	t.Fatal("timed out waiting for exact HWID SQL state")
	return nil
}

func t275AssertRaw(t *testing.T, raw string, owner uuid.UUID, ports []string) {
	t.Helper()
	if !t275RawHasOwner(raw, owner, ports) {
		t.Fatal("raw subscription has the wrong HWID owner or ports")
	}
}

func t275RawHasOwner(raw string, owner uuid.UUID, ports []string) bool {
	want := make(map[string]bool, len(ports))
	for _, port := range ports {
		want[port] = true
	}
	got := make(map[string]bool)
	lines := strings.Split(strings.TrimSpace(raw), "\n")
	if len(lines) != len(want) {
		return false
	}
	for _, line := range lines {
		parsed, err := url.Parse(strings.TrimSpace(line))
		if err != nil || parsed.Scheme != "vless" || parsed.Hostname() != "127.0.0.1" || parsed.User == nil {
			return false
		}
		if _, hasPassword := parsed.User.Password(); hasPassword {
			return false
		}
		if parsed.User.Username() != owner.String() {
			return false
		}
		port := parsed.Port()
		if !want[port] || got[port] || parsed.Query().Get("type") != "raw" || parsed.Query().Get("security") != "none" || parsed.Query().Get("encryption") != "none" || parsed.Query().Get("flow") != "" {
			return false
		}
		got[port] = true
	}
	if len(got) != len(want) {
		return false
	}
	for port := range want {
		if !got[port] {
			return false
		}
	}
	return true
}

func t275DeviceID(t *testing.T, row map[string]any) uuid.UUID {
	t.Helper()
	id, err := uuid.Parse(mapString(row, "id"))
	if err != nil {
		t.Fatal("HWID device API returned an invalid id")
	}
	return id
}
