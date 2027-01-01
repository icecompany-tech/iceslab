package parity_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
)

// This is an isolated rehearsal for identical legacy and current tokens.
// The old side is an independent fixture. Never derive its owner from the
// current token lookup, or the swapped-owner negative control becomes vacuous.
func legacyEdgeAllowed(alias string, oldOwner uuid.UUID, token string, currentOwner uuid.UUID) bool {
	return oldOwner != uuid.Nil && oldOwner == currentOwner && alias == token &&
		regexp.MustCompile("^[A-Za-z0-9_-]{8,128}$").MatchString(alias)
}

func legacyEdgeCaddy(t *testing.T, upstream string, aliases []string) string {
	t.Helper()
	base, _ := startLegacyEdge(t, upstream, aliases)
	return base
}

func startLegacyEdge(t *testing.T, upstream string, aliases []string) (string, func()) {
	t.Helper()
	bin := os.Getenv("ICESLAB_E4_CADDY_BIN")
	info, err := os.Lstat(bin)
	if err != nil || !filepath.IsAbs(bin) || !info.Mode().IsRegular() || info.Mode()&0111 == 0 {
		t.Fatal("expected an absolute pinned Caddy binary")
	}
	file, err := os.Open(bin)
	if err != nil {
		t.Fatal("cannot open Caddy")
	}
	h := sha256.New()
	_, err = io.Copy(h, file)
	if file.Close() != nil || err != nil || hex.EncodeToString(h.Sum(nil)) != os.Getenv("ICESLAB_E4_CADDY_SHA256") {
		t.Fatal("Caddy digest mismatch")
	}
	host, _, err := net.SplitHostPort(upstream)
	if err != nil || host != "127.0.0.1" || len(aliases) != 2 || aliases[0] == aliases[1] {
		t.Fatal("invalid synthetic legacy edge")
	}
	addr := e4FreeAddress(t)
	// Only the test aliases can reach the Go subscription listener. No
	// redirect, fallback to the SPA, saved config, inherited proxy or PG env.
	config := fmt.Sprintf(`{
	admin off
	persist_config off
	auto_https off
}
http://%s {
	bind 127.0.0.1
	@known {
		method GET
		path /%s /%s
	}
	handle @known {
		rewrite * /sub{path}
		reverse_proxy %s
	}
	respond 404
}
`, addr, aliases[0], aliases[1], upstream)
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	dir := t.TempDir()
	cmd := exec.CommandContext(ctx, bin, "run", "--config", "-", "--adapter", "caddyfile")
	cmd.Stdin = strings.NewReader(config)
	cmd.Dir = dir
	cmd.Env = []string{"HOME=" + dir, "XDG_DATA_HOME=" + dir, "XDG_CONFIG_HOME=" + dir, "GOMAXPROCS=2"}
	if err := cmd.Start(); err != nil {
		cancel()
		t.Fatal("Caddy could not start")
	}
	stop := sync.OnceFunc(func() { cancel(); _ = cmd.Wait() })
	t.Cleanup(stop)
	for until := time.Now().Add(4 * time.Second); time.Now().Before(until); time.Sleep(25 * time.Millisecond) {
		conn, err := net.DialTimeout("tcp", addr, 150*time.Millisecond)
		if err == nil {
			_ = conn.Close()
			return "http://" + addr, stop
		}
	}
	t.Fatal("Caddy did not become ready")
	return "", nil
}

func checkLegacyEdge(t *testing.T, f productAccessOperator, fixture productAccessFixture, tokenA, tokenB string) {
	t.Helper()
	if !legacyEdgeAllowed("product-access-token-a", fixture.userA, tokenA, fixture.userA) ||
		!legacyEdgeAllowed("product-access-token-b", fixture.userB, tokenB, fixture.userB) ||
		legacyEdgeAllowed(tokenA, fixture.userB, tokenA, fixture.userA) ||
		legacyEdgeAllowed("paccess-a", fixture.userA, tokenA, fixture.userA) {
		t.Fatal("ambiguous alias, mismatched owner or changed token")
	}
	base := legacyEdgeCaddy(t, f.sub.Listen, []string{tokenA, tokenB})
	client := &http.Client{Transport: &http.Transport{DisableKeepAlives: true}, Timeout: 3 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	get := func(path string, status int) []byte {
		t.Helper()
		req, err := http.NewRequestWithContext(f.ctx, http.MethodGet, path, nil)
		if err != nil {
			t.Fatal("build synthetic legacy request")
		}
		req.Header.Set("User-Agent", "e4-product-access-fixture")
		req.Header.Set("X-Hwid", "e4-product-access-device")
		res, err := client.Do(req)
		if err != nil {
			t.Fatal("request synthetic legacy subscription")
		}
		defer res.Body.Close()
		body, err := io.ReadAll(io.LimitReader(res.Body, 1<<20))
		if err != nil || len(body) >= 1<<20 || res.StatusCode != status || res.Header.Get("Location") != "" {
			t.Fatalf("legacy edge status %d, expected %d without redirects", res.StatusCode, status)
		}
		return body
	}
	const query = "?format=raw&protocols=xray"
	for _, u := range []struct {
		token   string
		owner   uuid.UUID
		granted bool
	}{{tokenA, fixture.userA, true}, {tokenB, fixture.userB, false}} {
		body := get(base+"/"+u.token+query, 200)
		raw := string(body)
		if !bytes.Equal(body, get("http://"+f.sub.Listen+"/sub/"+u.token+query, 200)) ||
			!rawHasVLESSPort(raw, "444") || rawHasVLESSPort(raw, "443") != u.granted {
			t.Fatal("legacy and native subscription scopes differ")
		}
		for line := range strings.Lines(raw) {
			parsed, err := url.Parse(strings.TrimSpace(line))
			if err != nil || parsed.Scheme != "vless" || parsed.User == nil || parsed.User.Username() != u.owner.String() {
				t.Fatal("legacy link received another owner's profile")
			}
		}
	}
	get(base+"/"+tokenA+query+"&format=json", 400)
	get(base+"/paccess-a", 404)
	get(base+"/api/auth/status", 404)
	get(base+"/sub/"+tokenB, 404)
}
