package parity_test

import (
	"bufio"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"
)

// Stop the legacy edge first. No credential goes to a browser until the
// operator API identifies the replacement link and the original owner.
func checkIndependentCard(t *testing.T, f productAccessOperator, edge, fresh, host string, x productAccessFixture) {
	t.Helper()
	old, err := url.Parse(edge)
	if err != nil || old.Hostname() != "127.0.0.1" {
		t.Fatal("invalid old edge")
	}
	offline := func() {
		t.Helper()
		if c, e := net.DialTimeout("tcp", old.Host, time.Second); e == nil {
			c.Close()
			t.Fatal("legacy edge still running")
		}
	}
	offline()
	load := func() []string {
		t.Helper()
		status, user := f.request(t, true, "GET", "/api/users/"+x.userA.String(), nil, f.origin)
		if status != 200 || mapString(user, "id") != x.userA.String() || mapString(user, "username") != "product-access-a" ||
			mapString(user, "subscriptionToken") != fresh || len(fresh) != 43 || mapString(user, "status") != "active" || user["subRevokedAt"] != nil {
			t.Fatalf("unexpected refreshed operator user status=%d", status)
		}
		code, auth := f.request(t, true, "GET", "/api/auth/status", nil, f.origin)
		panel, ok := auth["panel"].(map[string]any)
		if code != 200 || !ok || mapString(panel, "publicUrl") != "https://"+host || mapString(panel, "subscriptionPathPrefix") != "/sub" {
			t.Fatalf("unexpected operator origin status=%d", code)
		}
		code, list := f.request(t, true, "GET", "/api/users/"+x.userA.String()+"/endpoints", nil, f.origin)
		rows, _ := list["endpoints"].([]any)
		if code != http.StatusOK || len(rows) != 2 || !endpointContainsPort(list, 443) || !endpointContainsPort(list, 444) {
			t.Fatalf("wrong card endpoint scope status=%d count=%d", code, len(rows))
		}
		var protocol string
		for _, raw := range rows {
			row, _ := raw.(map[string]any)
			protocol = mapString(row, "protocol")
			u, parseErr := url.Parse(mapString(row, "uri"))
			if protocol != "xray" || parseErr != nil || u.Scheme != "vless" || u.User == nil || u.User.Username() != x.userA.String() || u.Port() != fmt.Sprint(mapInt64(row, "port")) {
				t.Fatal("wrong card owner or endpoint protocol")
			}
		}
		return []string{mapString(user, "id"), mapString(user, "username"), fresh, mapString(panel, "publicUrl"), mapString(panel, "subscriptionPathPrefix"), protocol}
	}
	fixture := load()
	path := "/sub/" + url.PathEscape(fresh) + "?protocols=xray"
	address := "https://" + host + path
	paired := os.Getenv("ICESLAB_E4_T20_CARD")
	if paired != "" {
		if paired != "1" {
			t.Fatal("invalid card test option")
		}
		// These extra descriptors are anonymous pipes from the local browser
		// harness. Never include the one-use test token in test output or argv.
		out, in := os.NewFile(3, "card-to-browser"), os.NewFile(4, "card-from-browser")
		for _, pipe := range []*os.File{out, in} {
			if pipe == nil {
				t.Fatal("missing card pipe")
			}
			st, err := pipe.Stat()
			if err != nil || st.Mode()&os.ModeNamedPipe == 0 {
				t.Fatal("expected private card pipes")
			}
		}
		defer out.Close()
		defer in.Close()
		scan := bufio.NewScanner(io.LimitReader(in, 1024))
		send := func(v any) {
			t.Helper()
			if json.NewEncoder(out).Encode(v) != nil {
				t.Fatal("card pipe closed")
			}
		}
		expect := func(want string) {
			t.Helper()
			if !scan.Scan() || scan.Text() != want {
				t.Fatal("card protocol mismatch")
			}
		}
		// Only the synthetic operator fields needed to bind the browser fixture.
		expect("T20/1")
		send(fixture)
		for _, width := range []string{"1440", "390"} {
			expect("read " + width)
			send(load())
			expect(fmt.Sprintf("qr %s %x", width, sha256.Sum256([]byte(address))))
		}
	}
	offline()
	// Only the path of the exact expected QR may reach the isolated RunSub
	// origin. No external DNS resolution, public certificate or client import.
	req, err := http.NewRequestWithContext(f.ctx, "GET", f.sub.PublicOrigin+path, nil)
	if err != nil {
		t.Fatal("new subscription request")
	}
	req.Header.Set("User-Agent", "S2Fixture")
	req.Header.Set("X-Hwid", "s2-device")
	client := http.Client{Timeout: 4 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	res, err := client.Do(req)
	if err != nil {
		t.Fatal("new subscription unavailable")
	}
	defer res.Body.Close()
	data, err := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	text := string(data)
	if err != nil || len(data) >= 1<<20 || res.StatusCode != 200 || !strings.Contains(text, x.userA.String()) || strings.Contains(text, x.userB.String()) ||
		!strings.Contains(text, "port: 443") || !strings.Contains(text, "port: 444") || !strings.Contains(text, "S2Stable") {
		t.Fatalf("wrong replacement profile status=%d", res.StatusCode)
	}
	offline()
	if paired != "" {
		t.Log("T20 offline edge card verified")
	}
}
