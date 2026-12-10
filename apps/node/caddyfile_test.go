package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"
)

// A-267: the host Caddyfile masks subscription and bootstrap tokens in Caddy's
// logs. The installer writes it once, so deploy.sh renders it again on every
// update (refresh_host_caddyfile in scripts/ops/_lib.sh), or an operator who
// updated would keep a Caddy writing tokens into access.log.
//
// вљ  Reads files outside the package: `go test -count=1` locally. Needs bash.

const (
	panelInstaller = "../../scripts/install-iceslab.sh"
	opsLib         = "../../scripts/ops/_lib.sh"
)

// caddyfileFunc: write_caddyfile() as written, heredoc and all. The heredoc
// closes its own site blocks with `}` at column 0, so the function ends at
// the `}` after `EOF`, not at the first one.
func caddyfileFunc(t *testing.T, path string) string {
	t.Helper()
	blob, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	s := strings.ReplaceAll(string(blob), "\r\n", "\n")
	start := strings.Index(s, "\nwrite_caddyfile() {\n")
	if start == -1 {
		t.Fatalf("%s has no write_caddyfile()", path)
	}
	end := strings.Index(s[start:], "\nEOF\n}\n")
	if end == -1 {
		t.Fatalf("%s: write_caddyfile() has no end", path)
	}
	return s[start : start+end+len("\nEOF\n}\n")]
}

// The installer runs curl-piped and cannot source _lib.sh, so the function is
// in both. A fix made in one copy and not the other would give a fresh install
// one file and the next deploy another.
func TestTheHostCaddyfileIsWrittenByOneFunction(t *testing.T) {
	if a, b := caddyfileFunc(t, panelInstaller), caddyfileFunc(t, opsLib); a != b {
		t.Errorf("write_caddyfile differs between install-iceslab.sh and scripts/ops/_lib.sh:\n--- installer\n%s\n--- _lib.sh\n%s", a, b)
	}
	read := func(p string) string {
		blob, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		return strings.ReplaceAll(string(blob), "\r\n", "\n")
	}
	if a, b := fnBody(t, read(panelInstaller), "prepare_caddy_logs"), fnBody(t, read(opsLib), "prepare_caddy_logs"); a != b {
		t.Errorf("prepare_caddy_logs differs between install-iceslab.sh and scripts/ops/_lib.sh:\n--- installer\n%s\n--- _lib.sh\n%s", a, b)
	}
}

const legacyCaddyfile = `panel.example.com {
  log {
    output file /var/log/caddy/access.log
    format json
  }
  reverse_proxy 127.0.0.1:8080
}

# Anti-probing: bare-IP / unknown hostname requests on :443 get a silent 204
# so scanners can't fingerprint Iceslab.
:443 {
  tls internal
  respond 204
}
`

type caddyRefresh struct {
	out, calls, file string
	backups          []string
	stamp            string
}

// runRefresh: the file in place (empty: none), whether a stamp of it lies
// beside it, the env file's lines, and whether `caddy validate` passes.
func runRefresh(t *testing.T, existing string, stamped bool, env string, validates bool) caddyRefresh {
	t.Helper()
	bash := needBash(t)
	dir := t.TempDir()
	file := filepath.Join(dir, "Caddyfile")
	stamp := filepath.Join(dir, ".iceslab-caddyfile.sha256")
	envFile := filepath.Join(dir, ".env.production")
	calls := filepath.Join(dir, "calls")
	if existing != "" {
		if err := os.WriteFile(file, []byte(existing), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(envFile, []byte(env), 0o600); err != nil {
		t.Fatal(err)
	}
	note := `echo "$(basename "$0") $*" >>'` + calls + "'\n"
	validate := "exit 0\n"
	if !validates {
		validate = "exit 1\n"
	}
	bin := stubs(t, map[string]string{
		"caddy":     note + validate,
		"systemctl": note + "exit 0\n",
	})
	prog := "set -euo pipefail\nLIB_PREFIX=test\nsource '" + opsLib + "'\n"
	if stamped {
		prog += "sha256sum '" + file + "' | cut -d' ' -f1 >'" + stamp + "'\n"
	}
	prog += "CADDYFILE_PATH='" + file + "' ENV_FILE='" + envFile + "' refresh_host_caddyfile\necho DONE\n"
	cmd := exec.Command(bash, "-c", prog)
	cmd.Env = []string{"PATH=" + bin + ":/usr/bin:/bin"}
	out, err := cmd.CombinedOutput()
	if err != nil || !strings.Contains(string(out), "DONE") {
		t.Fatalf("refresh_host_caddyfile: %v\n%s", err, out)
	}
	r := caddyRefresh{out: string(out)}
	if b, err := os.ReadFile(calls); err == nil {
		r.calls = string(b)
	}
	if b, err := os.ReadFile(file); err == nil {
		r.file = string(b)
	}
	if b, err := os.ReadFile(stamp); err == nil {
		r.stamp = strings.TrimSpace(string(b))
	}
	r.backups, _ = filepath.Glob(file + ".bak.*")
	return r
}

func assertRewritten(t *testing.T, what string, r caddyRefresh, prefix string) {
	t.Helper()
	for _, want := range []string{
		"panel.example.com, http://panel.example.com {",
		"reverse_proxy 127.0.0.1:8080",
		"log iceslab_secret_paths",
		"@secret_paths path " + prefix + "/* /api/internal/bootstrap/* /api/internal/core-files/* /api/users/by-subscription-token/* /api/settings/subscription/preview/* /v1/subscriptions/*",
		"include http.log.error",
		"trusted_proxies static 173.245.48.0/20 ",
		"trusted_proxies_strict\n",
	} {
		if !strings.Contains(r.file, want) {
			t.Errorf("%s: the new file has no %q:\n%s", what, want, r.file)
		}
	}
	if !strings.Contains(r.calls, "caddy validate") || !strings.Contains(r.calls, "systemctl reload caddy") {
		t.Errorf("%s: not validated and reloaded:\n%s", what, r.calls)
	}
	if len(r.backups) != 1 {
		t.Errorf("%s: want one backup of the old file, got %v", what, r.backups)
	}
	if r.stamp == "" {
		t.Errorf("%s: no stamp of the new file, the next deploy would call it edited", what)
	}
}

func TestADeployRewritesTheHostCaddyfileTheInstallerWrote(t *testing.T) {
	// A panel installed with v0.2.1: no stamp, the file exactly as written then.
	r := runRefresh(t, legacyCaddyfile, false, "", true)
	assertRewritten(t, "v0.2.1 file", r, "/sub")

	// Installed later: the stamp says the file is still ours, whatever it holds.
	r = runRefresh(t, "panel.example.com {\n  reverse_proxy 127.0.0.1:8080\n}\n", true, "SUBSCRIPTION_PATH_PREFIX=/s3cr3t\n", true)
	assertRewritten(t, "stamped file", r, "/s3cr3t")

	// And the deploy after it finds nothing to do: no rewrite, no reload.
	again := runRefresh(t, r.file, true, "SUBSCRIPTION_PATH_PREFIX=/s3cr3t\n", true)
	// prepare_caddy_logs still asks systemctl for Caddy's user; no reload.
	if !strings.Contains(again.out, "already current") || strings.Contains(again.calls, "systemctl reload") {
		t.Errorf("a current file was rewritten or reloaded:\n%s\ncalls:\n%s", again.out, again.calls)
	}
}

func TestADeployLeavesAnEditedHostCaddyfileAlone(t *testing.T) {
	edited := strings.Replace(legacyCaddyfile, "  reverse_proxy", "  encode gzip\n  reverse_proxy", 1)
	r := runRefresh(t, edited, false, "", true)
	if r.file != edited {
		t.Errorf("an edited file was rewritten:\n%s", r.file)
	}
	if !strings.Contains(r.out, "edited by hand") || strings.Contains(r.calls, "systemctl") {
		t.Errorf("want a warning and no reload, got:\n%s\ncalls:\n%s", r.out, r.calls)
	}
}

func TestADeployKeepsTheOldHostCaddyfileWhenTheNewOneDoesNotValidate(t *testing.T) {
	r := runRefresh(t, legacyCaddyfile, false, "", false)
	// prepare_caddy_logs asks systemctl which user Caddy runs as before the
	// validate, so only a reload counts here.
	if r.file != legacyCaddyfile || len(r.backups) != 0 || strings.Contains(r.calls, "systemctl reload") {
		t.Errorf("a file that does not validate was put in place:\n%s\ncalls:\n%s", r.file, r.calls)
	}
}

// Caddy keeps a file log open across reloads and hands the same writer to the
// next config (see caddy_restart_if_stale_logs in _lib.sh), so a log removed
// under it is written into the removed file until a restart. The function
// restarts exactly then: a named log held as В«(deleted)В».
func TestCaddyRestartsOnlyWhenItHoldsARemovedLog(t *testing.T) {
	bash := needBash(t)
	run := func(t *testing.T, links map[string]string) (string, string) {
		t.Helper()
		dir := t.TempDir()
		fdDir := filepath.Join(dir, "proc", "4242", "fd")
		if err := os.MkdirAll(fdDir, 0o755); err != nil {
			t.Fatal(err)
		}
		for name, target := range links {
			// A symlink's target can be any text: the kernel's В«(deleted)В»
			// suffix included.
			if err := os.Symlink(target, filepath.Join(fdDir, name)); err != nil {
				t.Fatal(err)
			}
		}
		caddyfile := filepath.Join(dir, "Caddyfile")
		if err := os.WriteFile(caddyfile, []byte(legacyCaddyfile+"x {\n  log y {\n    output file /var/log/caddy/access-masked.log {\n      roll_size 10MiB\n    }\n  }\n}\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		calls := filepath.Join(dir, "calls")
		bin := stubs(t, map[string]string{
			"systemctl": `echo "systemctl $*" >>'` + calls + `'
case "$1" in
  show) echo 4242 ;;
  is-active) echo active ;;
esac
exit 0
`,
		})
		prog := "set -euo pipefail\nLIB_PREFIX=test\nsource '" + opsLib + "'\nCADDY_PROC='" + filepath.Join(dir, "proc") + "' caddy_restart_if_stale_logs '" + caddyfile + "'\necho DONE\n"
		cmd := exec.Command(bash, "-c", prog)
		cmd.Env = []string{"PATH=" + bin + ":/usr/bin:/bin"}
		out, err := cmd.CombinedOutput()
		if err != nil || !strings.Contains(string(out), "DONE") {
			t.Fatalf("caddy_restart_if_stale_logs: %v\n%s", err, out)
		}
		c, _ := os.ReadFile(calls)
		return string(out), string(c)
	}

	out, calls := run(t, map[string]string{
		"7":  "/var/log/caddy/access-masked.log (deleted)",
		"13": "/var/log/caddy/access.log",
	})
	if !strings.Contains(calls, "systemctl restart caddy") || !strings.Contains(out, "access-masked.log into a removed file") {
		t.Errorf("a removed log held open did not restart Caddy:\n%s\ncalls:\n%s", out, calls)
	}

	for what, links := range map[string]map[string]string{
		"logs open, none removed":  {"7": "/var/log/caddy/access-masked.log", "13": "/var/log/caddy/access.log"},
		"a removed file not a log": {"9": "/tmp/whatever (deleted)"},
	} {
		out, calls := run(t, links)
		if strings.Contains(calls, "restart") {
			t.Errorf("%s: Caddy restarted for nothing:\n%s\ncalls:\n%s", what, out, calls)
		}
	}
}

// refresh_host_caddyfile asks after both of its outcomes that touch a running
// Caddy: the re-render and В«already currentВ».
func TestTheRefreshChecksForRemovedLogsOnBothPaths(t *testing.T) {
	blob, err := os.ReadFile(opsLib)
	if err != nil {
		t.Fatal(err)
	}
	body := fnBody(t, strings.ReplaceAll(string(blob), "\r\n", "\n"), "refresh_host_caddyfile")
	if n := strings.Count(body, `caddy_restart_if_stale_logs "$file"`); n != 2 {
		t.Errorf("refresh_host_caddyfile calls caddy_restart_if_stale_logs %d times, want 2 (after the reload, and when already current)", n)
	}
}

// A-009: the file write_caddyfile renders is one the real Caddy loads, with
// trusted_proxies and trusted_proxies_strict in it. The refresh tests stub
// `caddy validate`; this one asks caddy-naive, a Caddy 2.11 with one more
// module, which CI builds for the naive adapter anyway. The log paths move
// into the test's directory: validate opens every log the file names.
func TestTheHostCaddyfileValidatesWithTheRealCaddy(t *testing.T) {
	bin := os.Getenv("CADDY_NAIVE_BIN")
	if bin == "" {
		t.Skip("CADDY_NAIVE_BIN not set: the host Caddyfile is not validated by a real caddy here")
	}
	bash := needBash(t)
	dir := t.TempDir()
	file := filepath.Join(dir, "Caddyfile")
	prog := "set -euo pipefail\nLIB_PREFIX=test\nsource '" + opsLib + "'\nPANEL_DOMAIN=panel.example.com FRONTEND_PORT=8080 write_caddyfile '" + file + "'\n"
	if out, err := exec.Command(bash, "-c", prog).CombinedOutput(); err != nil {
		t.Fatalf("write_caddyfile: %v\n%s", err, out)
	}
	blob, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	rendered := string(blob)
	for _, want := range []string{"    trusted_proxies static 173.245.48.0/20 ", "    trusted_proxies_strict\n"} {
		if !strings.Contains(rendered, want) {
			t.Errorf("the rendered Caddyfile has no %q", want)
		}
	}
	local := strings.ReplaceAll(rendered, "/var/log/caddy/", dir+"/")
	if err := os.WriteFile(file, []byte(local), 0o644); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(bin, "validate", "--config", file, "--adapter", "caddyfile")
	cmd.Env = append(os.Environ(), "HOME="+dir, "XDG_DATA_HOME="+dir, "XDG_CONFIG_HOME="+dir)
	if out, err := cmd.CombinedOutput(); err != nil || !strings.Contains(string(out), "Valid configuration") {
		t.Errorf("caddy validate refused the host Caddyfile: %v\n%s", err, out)
	}
}

func TestADeployWithoutAHostCaddyDoesNothing(t *testing.T) {
	r := runRefresh(t, "", false, "", true)
	if !strings.Contains(r.out, "nothing to refresh") || r.calls != "" {
		t.Errorf("a bare-IP install was touched:\n%s\ncalls:\n%s", r.out, r.calls)
	}
}

type caddyRequestLog struct {
	Logger  string
	Status  int
	Request struct {
		URI      string
		ClientIP string `json:"client_ip"`
		RemoteIP string `json:"remote_ip"`
		Headers  map[string][]string
	}
	ResponseHeaders map[string][]string `json:"resp_headers"`
}

func TestHostCaddyMasksSubscriptionTokensInEveryLog(t *testing.T) {
	bin := os.Getenv("CADDY_NAIVE_BIN")
	if bin == "" {
		t.Skip("CADDY_NAIVE_BIN not set: this test sends real HTTP requests through Caddy")
	}

	for _, prefix := range []string{"/sub", "/v1", "/custom_9"} {
		t.Run(prefix[1:], func(t *testing.T) {
			bash := needBash(t)
			dir := t.TempDir()
			encodedPrefix := fmt.Sprintf("/%%%02X%s", prefix[1], prefix[2:])
			normalizedPath := prefix + "/../" + prefix[1:] + "/"
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/api/auth/login":
					w.WriteHeader(http.StatusUnauthorized)
				case "/.env":
					w.WriteHeader(http.StatusNotFound)
				case "/ambiguous-redirect":
					w.Header().Set("Location", "https://localhost"+normalizedPath+"fake-location")
					w.WriteHeader(http.StatusTemporaryRedirect)
				case "/redirect":
					w.Header().Set("Location", "/v1/subscriptions/fake-redirect-secret")
					w.WriteHeader(http.StatusTemporaryRedirect)
				default:
					w.WriteHeader(http.StatusOK)
				}
			}))
			defer upstream.Close()

			reservePort := func() net.Listener {
				t.Helper()
				listener, err := net.Listen("tcp", "127.0.0.1:0")
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = listener.Close() })
				return listener
			}
			httpListener, httpsListener := reservePort(), reservePort()
			httpAddr, httpsAddr := httpListener.Addr().String(), httpsListener.Addr().String()
			httpPort := strings.TrimPrefix(httpAddr, "127.0.0.1:")
			httpsPort := strings.TrimPrefix(httpsAddr, "127.0.0.1:")
			file := filepath.Join(dir, "Caddyfile")
			script := "set -euo pipefail\nLIB_PREFIX=test\nsource '" + opsLib + "'\n" +
				"PANEL_DOMAIN=localhost FRONTEND_PORT=" + strings.TrimPrefix(upstream.URL, "http://127.0.0.1:") +
				" SUB_PREFIX=" + prefix + " write_caddyfile '" + file + "'\n"
			if out, err := exec.Command(bash, "-c", script).CombinedOutput(); err != nil {
				t.Fatalf("write_caddyfile: %v\n%s", err, out)
			}
			cfg, err := os.ReadFile(file)
			if err != nil {
				t.Fatal(err)
			}
			// Exercise the generated panel site over loopback; keep the real
			// access and error loggers and avoid all privileged listeners.
			panel, _, ok := strings.Cut(string(cfg), "\n# Anti-probing:")
			if !ok {
				t.Fatal("generated config has no anti-probing site separator")
			}
			panel = strings.Replace(panel, "\n{\n", "\n{\n  admin off\n  local_certs\n  skip_install_trust\n"+
				"  default_bind 127.0.0.1\n  http_port "+httpPort+"\n  https_port "+httpsPort+"\n", 1)
			panel = strings.ReplaceAll(panel, "/var/log/caddy/", filepath.ToSlash(dir)+"/")
			if err := os.WriteFile(file, []byte(panel), 0o600); err != nil {
				t.Fatal(err)
			}
			journalPath := filepath.Join(dir, "journal.log")
			journal, err := os.Create(journalPath)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = journal.Close() }()
			ctx, cancel := context.WithCancel(context.Background())
			cmd := exec.CommandContext(ctx, bin, "run", "--config", file, "--adapter", "caddyfile")
			cmd.Env = append(os.Environ(), "HOME="+dir, "XDG_DATA_HOME="+dir, "XDG_CONFIG_HOME="+dir)
			cmd.Stdout, cmd.Stderr = journal, journal
			_ = httpListener.Close()
			_ = httpsListener.Close()
			if err := cmd.Start(); err != nil {
				cancel()
				t.Fatal(err)
			}
			defer func() { cancel(); _ = cmd.Wait() }()

			until := time.Now().Add(12 * time.Second)
			tlsConfig := &tls.Config{ServerName: "localhost", MinVersion: tls.VersionTLS12, RootCAs: x509.NewCertPool()}
			rootCA := filepath.Join(dir, "caddy", "pki", "authorities", "local", "root.crt")
			for {
				cert, readErr := os.ReadFile(rootCA)
				if readErr == nil && tlsConfig.RootCAs.AppendCertsFromPEM(cert) {
					conn, dialErr := tls.DialWithDialer(&net.Dialer{Timeout: 250 * time.Millisecond}, "tcp", httpsAddr, tlsConfig)
					if dialErr == nil {
						_ = conn.Close()
						break
					}
				}
				if time.Now().After(until) {
					out, _ := os.ReadFile(journalPath)
					t.Fatalf("Caddy did not start:\n%s", out)
				}
				time.Sleep(25 * time.Millisecond)
			}

			client := &http.Client{
				Transport:     &http.Transport{DisableKeepAlives: true, TLSClientConfig: tlsConfig},
				Timeout:       3 * time.Second,
				CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
			}
			forwarded := map[string]string{
				"X-Forwarded-For":  "203.0.113.41",
				"CF-Connecting-IP": "203.0.113.42",
				"X-Real-IP":        "203.0.113.43",
				"Forwarded":        "for=203.0.113.44",
			}
			request := func(method, path string, want int, referers ...string) {
				t.Helper()
				origin := "https://" + httpsAddr
				if want == http.StatusPermanentRedirect {
					origin = "http://" + httpAddr
				}
				req, err := http.NewRequestWithContext(ctx, method, origin+path, nil)
				if err != nil {
					t.Fatal(err)
				}
				req.Host = "localhost"
				for name, value := range forwarded {
					req.Header.Set(name, value)
				}
				for _, referer := range referers {
					req.Header.Add("Referer", referer)
				}
				res, err := client.Do(req)
				if err != nil {
					t.Fatal("Caddy did not return a response")
				}
				_ = res.Body.Close()
				if path == "/redirect" && res.Header.Get("Location") != "/v1/subscriptions/fake-redirect-secret" {
					t.Error("Caddy changed the Location sent to the client")
				}
				if want == http.StatusPermanentRedirect && res.Header.Get("Location") != "https://localhost"+path {
					t.Error("Caddy changed the HTTP-to-HTTPS redirect destination")
				}
				if res.StatusCode != want {
					t.Fatalf("Caddy returned HTTP %d, want %d", res.StatusCode, want)
				}
			}
			absoluteRequest := func(path, referer string, want int) {
				t.Helper()
				conn, err := tls.DialWithDialer(&net.Dialer{Timeout: 3 * time.Second}, "tcp", httpsAddr, tlsConfig)
				if err != nil {
					t.Fatal("could not connect to Caddy for the request-target check")
				}
				defer func() { _ = conn.Close() }()
				if err := conn.SetDeadline(time.Now().Add(3 * time.Second)); err != nil {
					t.Fatal(err)
				}
				req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://localhost"+path, nil)
				if err != nil {
					t.Fatal("could not construct the synthetic request")
				}
				req.Close = true
				req.Header.Set("Referer", referer)
				if err := req.WriteProxy(conn); err != nil {
					t.Fatal("could not send the synthetic request-target")
				}
				resp, err := http.ReadResponse(bufio.NewReader(conn), req)
				if err != nil {
					t.Fatal("Caddy did not respond to the synthetic request-target")
				}
				_ = resp.Body.Close()
				if resp.StatusCode != want {
					t.Fatalf("Caddy returned HTTP %d for absolute-form, want %d", resp.StatusCode, want)
				}
			}
			const publicTargetRef = "https://panel.example/ordinary-target-check"
			const privateTargetRef = "https://panel.example/private-target-check"
			const errorTargetRef = "https://panel.example/error-target-check"
			absoluteRequest("/status", publicTargetRef, 200)
			absoluteRequest(prefix+"/fake-absolute-target", privateTargetRef, 200)
			request(http.MethodPost, "/api/auth/login", 401,
				"https://panel.example/v1/subscriptions/fake-login-ref?kept=1",
				"https://"+prefix[1:]+"/from-here")
			request(http.MethodGet, "/.env", 404, "/v1/%73ubscriptions/fake-probe-ref")
			request(http.MethodGet, "/v1/subscriptions/fake-public-uri?format=raw", 200,
				"https://panel.example/v1/subscriptions/fake-masked-ref")
			request(http.MethodGet, "/v1/%73ubscriptions/fake-escaped-uri", 200)
			request(http.MethodGet, prefix+"/fake-legacy-uri", 200)
			request(http.MethodGet, "/redirect", 307)
			request(http.MethodGet, "/v1/subscriptions/fake-private-308?format=raw", 308,
				"https://panel.example/v1/subscriptions/fake-redirect-ref")
			request(http.MethodGet, prefix+"/fake-legacy-308", 308)
			request(http.MethodGet, "/.env", 308)
			request(http.MethodGet, encodedPrefix+"/fake-encoded-prefix", 200,
				"https://panel.example"+encodedPrefix+"/fake-encoded-referer")
			request(http.MethodGet, normalizedPath+"fake-normalized-path?keep=0", 308)
			request(http.MethodGet, prefix+"//fake-duplicate-separator", 200)
			request(http.MethodGet, "/ambiguous-redirect", 307)
			request(http.MethodGet, "/.git/config?cursor=%2F", 200)
			upstream.Close()
			absoluteRequest(prefix+"/fake-absolute-error", errorTargetRef, 502)
			request(http.MethodGet, normalizedPath+"fake-normalized-error", 502, normalizedPath+"fake-error-referer")
			request(http.MethodGet, "/v1/subscriptions/fake-error-uri", 502,
				"https://panel.example/v1/subscriptions/fake-error-ref")
			request(http.MethodGet, "/status", 502,
				"https://panel.example/v1/subscriptions/fake-plain-error-ref")

			type readLog struct {
				raw     []byte
				records []caddyRequestLog
			}
			read := func(path string) readLog {
				t.Helper()
				raw, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				log := readLog{raw: raw}
				for _, line := range bytes.Split(bytes.TrimSpace(raw), []byte("\n")) {
					var entry caddyRequestLog
					if json.Unmarshal(line, &entry) == nil && entry.Request.URI != "" {
						log.records = append(log.records, entry)
					}
				}
				return log
			}
			has := func(log readLog, uri string, status int, ip string, refs ...string) bool {
				for _, entry := range log.records {
					request := entry.Request
					if request.URI == uri && entry.Status == status && request.ClientIP == ip &&
						slices.Equal(request.Headers["Referer"], refs) {
						return true
					}
				}
				return false
			}
			normal := read(filepath.Join(dir, "access.log"))
			masked := read(filepath.Join(dir, "access-masked.log"))
			errors := read(journalPath)
			errors.records = slices.DeleteFunc(errors.records, func(entry caddyRequestLog) bool {
				return !strings.HasPrefix(entry.Logger, "http.log.error")
			})
			for _, log := range []readLog{normal, masked, errors} {
				if bytes.Contains(log.raw, []byte("fake-")) {
					t.Error("a synthetic subscription token escaped a Caddy log filter")
				}
			}
			for _, log := range []readLog{masked, errors} {
				for _, entry := range log.records {
					if entry.Request.ClientIP != "127.0.0.0" || entry.Request.RemoteIP != "127.0.0.0" {
						t.Error("a private log retained a full client or remote address")
					}
					for name := range entry.Request.Headers {
						for header := range forwarded {
							if strings.EqualFold(name, header) {
								t.Errorf("private Caddy log retained forwarding header %s", name)
							}
						}
					}
				}
				for _, value := range forwarded {
					if bytes.Contains(log.raw, []byte(value)) {
						t.Error("a private Caddy log retained a synthetic forwarded address")
					}
				}
			}
			for _, entry := range normal.records {
				if strings.HasPrefix(entry.Request.URI, "/v1/subscriptions/") || strings.HasPrefix(entry.Request.URI, prefix+"/") {
					t.Error("a subscription request bypassed the private Caddy logger")
				}
			}
			if !has(normal, "<token>", 200, "127.0.0.1", publicTargetRef) ||
				!has(masked, "<token>", 200, "127.0.0.0", privateTargetRef) ||
				!has(masked, "<token>", 502, "127.0.0.0", errorTargetRef) ||
				!has(errors, "<token>", 502, "127.0.0.0", errorTargetRef) {
				t.Error("a raw absolute-form target was not replaced as a whole")
			}
			if !has(normal, "/.env", 308, "127.0.0.1") ||
				!has(masked, "/v1/subscriptions/<token>?format=raw", 308, "127.0.0.0",
					"https://panel.example/v1/subscriptions/<token>") ||
				!has(masked, prefix+"/<token>", 308, "127.0.0.0") {
				t.Error("HTTP-to-HTTPS redirects did not preserve the appropriate log privacy")
			}
			if !has(normal, "/api/auth/login", 401, "127.0.0.1",
				"https://panel.example/v1/subscriptions/<token>?kept=1", "https://"+prefix[1:]+"/from-here") ||
				!has(normal, "/.env", 404, "127.0.0.1", "<token>") ||
				!has(normal, "/.git/config?cursor=%2F", 200, "127.0.0.1") {
				t.Error("ordinary access log lost fail2ban fields or redacted the wrong Referer")
			}
			for _, failPattern := range []string{
				`"client_ip":"127\.0\.0\.1".*"uri":"/api/auth/login".*"status":401`,
				`"client_ip":"127\.0\.0\.1".*"uri":"/\.env"`,
			} {
				if !regexp.MustCompile(failPattern).Match(normal.raw) {
					t.Error("an existing fail2ban expression does not match the ordinary access log")
				}
			}
			if !has(normal, "/status", 502, "127.0.0.1", "https://panel.example/v1/subscriptions/<token>") {
				t.Error("ordinary access log lacks the redacted 502 record")
			}
			if !has(masked, "/v1/subscriptions/<token>?format=raw", 200, "127.0.0.0",
				"https://panel.example/v1/subscriptions/<token>") ||
				!has(masked, "<token>", 200, "127.0.0.0") ||
				!has(masked, prefix+"/<token>", 200, "127.0.0.0") ||
				!has(masked, "/v1/subscriptions/<token>", 502, "127.0.0.0",
					"https://panel.example/v1/subscriptions/<token>") {
				t.Error("masked access log lacks a public, escaped, legacy, or failed request")
			}
			hasLocation := func(log readLog, uri, location string, status int) bool {
				for _, entry := range log.records {
					if entry.Request.URI == uri && entry.Status == status &&
						slices.Equal(entry.ResponseHeaders["Location"], []string{location}) {
						return true
					}
				}
				return false
			}
			if !hasLocation(normal, "/redirect", "/v1/subscriptions/<token>", 307) ||
				!hasLocation(normal, "/ambiguous-redirect", "<token>", 307) ||
				!hasLocation(masked, "<token>", "<token>", 308) {
				t.Error("Caddy did not redact a canonical or ambiguous Location")
			}
			if !has(masked, "<token>", 200, "127.0.0.0", "<token>") ||
				!has(masked, "<token>", 308, "127.0.0.0") ||
				!has(errors, "<token>", 502, "127.0.0.0", "<token>") ||
				!has(masked, "<token>", 502, "127.0.0.0", "<token>") {
				t.Error("an ambiguous path or Referer was not replaced as a whole")
			}
			if !has(errors, "/v1/subscriptions/<token>", 502, "127.0.0.0", "https://panel.example/v1/subscriptions/<token>") ||
				!has(errors, "/status", 502, "127.0.0.0", "https://panel.example/v1/subscriptions/<token>") {
				t.Error("journal lacks one of the redacted upstream error records")
			}
		})
	}
}
