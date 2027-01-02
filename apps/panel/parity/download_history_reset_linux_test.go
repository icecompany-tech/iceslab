//go:build linux

package parity_test

import (
	"bufio"
	"bytes"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"os"
	"strings"
	"syscall"
	"testing"
	"time"
)

// Hold a real file GET open with a small receive window. Another subscriber
// must complete and reach the dashboard while the first writer is blocked.
func checkDownloadReset(t *testing.T, f productAccessOperator, x productAccessFixture, await func(string, func() bool), kill, start func()) {
	t.Helper()
	const route = "/sub/product-access-token-a/mihomo?template=M2Large"
	const marker = "M2LargeEnd"
	frame := "proxies: null\nproxy-groups:\n  - name: M2Large\n    type: select\nx-m2: " + string(bytes.Repeat([]byte("m"), 230<<10)) + marker + "\nrules:\n  - MATCH,M2Large\n"
	status, _ := f.request(t, true, "POST", "/api/subscription-templates", map[string]any{"name": "M2Large", "type": "mihomo", "body": frame}, f.origin)
	if status != 201 {
		t.Fatalf("reset fixture HTTP %d", status)
	}
	base := "http://" + f.sub.Listen
	var serving, errors, writes, waiting, uncertain int
	observe := func() bool {
		res, err := f.anon.Get(base + "/-/live")
		if err != nil {
			return false
		}
		defer res.Body.Close()
		var live struct{ FetchWriting, FetchWriteErrors, FetchWrites, FetchPending, FetchUncertain int }
		if res.StatusCode != 200 || json.NewDecoder(res.Body).Decode(&live) != nil {
			return false
		}
		serving, errors, writes, waiting, uncertain = live.FetchWriting, live.FetchWriteErrors, live.FetchWrites, live.FetchPending, live.FetchUncertain
		return true
	}
	// Wait for the template without generating a download event.
	await("large template", func() bool {
		res, err := f.anon.Head(base + route)
		if err != nil {
			return false
		}
		res.Body.Close()
		return res.StatusCode == 200
	})
	dial := net.Dialer{Timeout: 3 * time.Second, Control: func(_, _ string, c syscall.RawConn) error {
		var inner error
		if err := c.Control(func(fd uintptr) {
			inner = syscall.SetsockoptInt(int(fd), syscall.SOL_SOCKET, syscall.SO_RCVBUF, 1024)
			if inner == nil {
				inner = syscall.SetsockoptInt(int(fd), syscall.IPPROTO_TCP, syscall.TCP_MAXSEG, 536)
			}
		}); err != nil {
			return err
		}
		return inner
	}}
	hold := func(agent string) (*net.TCPConn, *http.Response, []byte) {
		t.Helper()
		conn, err := dial.DialContext(f.ctx, "tcp4", f.sub.Listen)
		if err != nil {
			t.Fatal("connect reset client")
		}
		t.Cleanup(func() { _ = conn.Close() })
		if conn.SetDeadline(time.Now().Add(15*time.Second)) != nil {
			t.Fatal("client deadline")
		}
		req, _ := http.NewRequestWithContext(f.ctx, "GET", base+route, nil)
		req.Header.Set("User-Agent", agent)
		if req.Write(conn) != nil {
			t.Fatal("request profile")
		}
		res, err := http.ReadResponse(bufio.NewReader(conn), req)
		if err != nil || res.StatusCode != 200 {
			t.Fatal("profile headers")
		}
		fragment := make([]byte, 128)
		if _, err := io.ReadFull(res.Body, fragment); err != nil {
			t.Fatal("incomplete initial fragment")
		}
		return conn.(*net.TCPConn), res, fragment
	}
	conn, res, fragment := hold("M2-abort")
	if !observe() || writes != 64 || errors != 0 {
		t.Fatalf("expected blocked server writer writes=%d errors=%d", writes, errors)
	}
	download := func(path, agent string) []byte {
		t.Helper()
		req, _ := http.NewRequestWithContext(f.ctx, "GET", base+path, nil)
		req.Header.Set("User-Agent", agent)
		res, err := f.anon.Do(req)
		if err != nil {
			t.Fatal("independent download unavailable")
		}
		defer res.Body.Close()
		data, err := io.ReadAll(io.LimitReader(res.Body, 1<<20))
		if err != nil || res.StatusCode != 200 || len(data) >= 1<<20 {
			t.Fatal("bad independent response")
		}
		return data
	}
	neighbor := download("/sub/product-access-token-b/raw", "M2-neighbor")
	if !bytes.Contains(neighbor, []byte("vless://"+x.userB.String()+"@")) || bytes.Contains(neighbor, []byte(x.userA.String())) {
		t.Fatal("wrong neighbor profile")
	}
	await("neighbor delivered while writer blocked", func() bool { return observe() && writes == 65 && waiting == 0 })
	count := func(agent string) int {
		t.Helper()
		var n int
		if f.pool.QueryRow(f.ctx, "SELECT count(*) FROM subscription_request_history WHERE user_agent=$1", agent).Scan(&n) != nil {
			t.Fatal("read transfer history")
		}
		return n
	}
	if count("M2-neighbor") != 1 || count("M2-abort") != 0 {
		t.Fatal("unfinished transfer already present in history")
	}
	if serving != 1 || uncertain != 0 {
		t.Fatal("missing in-flight indicator")
	}
	if conn.SetLinger(0) != nil || conn.Close() != nil {
		t.Fatal("reset download connection")
	}
	_ = res.Body.Close()
	await("writer observed reset", func() bool {
		return observe() && errors == 1 && writes == 65 && serving == 0 && waiting == 0 && uncertain == 0
	})
	complete := download(route, "M2-retry")
	if len(complete) < 230<<10 || !bytes.HasPrefix(complete, fragment) || !bytes.Contains(complete, []byte(marker)) || !bytes.Contains(complete, []byte(x.userA.String())) {
		t.Fatal("retry did not deliver full original profile")
	}
	await("retry confirmed", func() bool {
		return observe() && errors == 1 && writes == 66 && serving == 0 && waiting == 0 && uncertain == 0
	})
	if count("M2-abort") != 0 || count("M2-neighbor") != 1 || count("M2-retry") != 1 {
		t.Fatal("wrong final transfer counts")
	}
	// Kill the real server with the HTTP body in progress. The unnumbered
	// intent must remain visible on disk, but it cannot be replayed as success.
	interrupted, partial, prefix := hold("M2-interrupted")
	if !bytes.HasPrefix(complete, prefix) || !observe() || serving != 1 || writes != 66 || errors != 1 || waiting != 0 {
		t.Fatal("expected interrupted transfer")
	}
	kill()
	rest, readErr := io.ReadAll(io.LimitReader(partial.Body, 1<<20))
	partial.Body.Close()
	interrupted.Close()
	if readErr == nil || len(rest)+len(prefix) >= len(complete) || !bytes.HasPrefix(complete, append(prefix, rest...)) {
		t.Fatal("server stop did not truncate profile")
	}
	start()
	await("unresolved transfer after restart", func() bool {
		return observe() && serving == 0 && uncertain == 1 && writes == 0 && waiting == 0 && errors == 0
	})
	again := download(route, "M2-after-stop")
	if !bytes.Equal(again, complete) {
		t.Fatal("different profile after restart")
	}
	await("independent download after restart", func() bool {
		return observe() && writes == 1 && errors == 0 && uncertain == 1 && serving == 0 && waiting == 0
	})
	if count("M2-abort") != 0 || count("M2-interrupted") != 0 || count("M2-after-stop") != 1 || count("M2-neighbor") != 1 {
		t.Fatal("unexpected replay of incomplete transfer")
	}
	if names, err := os.ReadDir(f.sub.FetchJournalDir); err != nil || len(names) != 1 || !strings.HasSuffix(names[0].Name(), ".writing") {
		t.Fatal("interrupted transfer not retained")
	}
	status, list := f.request(t, true, "GET", "/api/dashboard/subscription-requests?days=1&limit=100", nil, f.origin)
	if status != 200 || mapInt64(list, "total") != 69 || mapInt64(list, "users") != 2 {
		t.Fatal("unexpected dashboard after reset")
	}
	status, summary := f.request(t, true, "GET", "/api/dashboard/insights?days=1", nil, f.origin)
	totals, _ := summary["subRequests"].(map[string]any)
	if status != 200 || mapInt64(totals, "total") != 69 || mapInt64(totals, "uniqueUsers") != 2 {
		t.Fatal("unexpected insights after reset")
	}
}
