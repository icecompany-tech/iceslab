package app

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"io"
	"log/slog"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/redis/go-redis/v9"
	"golang.org/x/crypto/bcrypt"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/access/auth"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/clientip"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/gate"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/schema"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/settings"
)

// TestPanelFeaturesLoginHarness compiles and runs only access/login.feature
// against the native stand. It is intentionally opt-in: the dedicated database
// must be provided through ICESLAB_FEATURES_DSN and must be on IPv4 loopback.
func TestPanelFeaturesLoginHarness(t *testing.T) {
	dsn := os.Getenv("ICESLAB_FEATURES_DSN")
	if dsn == "" {
		t.Skip("requires an isolated ICESLAB_FEATURES_DSN database")
	}
	parsed, err := url.Parse(dsn)
	if err != nil || (parsed.Scheme != "postgres" && parsed.Scheme != "postgresql") || parsed.Hostname() != "127.0.0.1" || parsed.Path != "/iceslab_features_test" || parsed.RawQuery != "sslmode=disable" || parsed.Fragment != "" {
		t.Fatal("ICESLAB_FEATURES_DSN must be /iceslab_features_test on 127.0.0.1 with sslmode=disable")
	}

	ctx := t.Context()
	setupCtx, setupCancel := context.WithTimeout(ctx, 90*time.Second)
	defer setupCancel()
	pool, err := pgxpool.New(setupCtx, dsn)
	if err != nil {
		t.Fatal("open dedicated features database")
	}
	t.Cleanup(pool.Close)
	var database string
	if err := pool.QueryRow(setupCtx, "SELECT current_database()").Scan(&database); err != nil {
		t.Fatal("verify dedicated features database")
	}
	if database != "iceslab_features_test" {
		t.Fatalf("ICESLAB_FEATURES_DSN selected database %q, want iceslab_features_test", database)
	}
	if err := schema.Up(setupCtx, dsn); err != nil {
		t.Fatal("apply stand migrations to the dedicated features database")
	}

	r := miniredis.RunT(t)
	redisClient := redis.NewClient(&redis.Options{Addr: r.Addr()})
	t.Cleanup(func() { _ = redisClient.Close() })

	adminID := uuid.New()
	username := "features-admin-" + shortRandomHex(t)
	password := "feature-password-" + shortRandomHex(t)
	hash, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.MinCost)
	if err != nil {
		t.Fatal("hash synthetic feature password")
	}
	if _, err := pool.Exec(ctx, "INSERT INTO admin_users(id,username,password_hash,updated_at) VALUES($1,$2,$3,now())", adminID, username, string(hash)); err != nil {
		t.Fatal("seed synthetic feature admin")
	}
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), "DELETE FROM admin_users WHERE id=$1", adminID)
	})

	secret := uuid.NewString()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	parts := Parts{
		Version: "features-harness",
		Redis:   redisClient,
		Client:  clientip.New(0),
		Gates:   gate.NewStore(redisClient),
		Logger:  logger,
		Settings: settings.Settings{
			JWTSecret: []byte(secret),
			Snapshot:  settings.SnapshotListener{HWIDMaxDevices: 1000},
		},
		Auth: auth.NewVerifier([]byte(secret), auth.NewDBStore(pool, redisClient), kernel.SystemClock{}, nil),
	}
	writer, err := newUserManagementWriter(pool, settings.Notifications{}, logger)
	if err != nil {
		t.Fatal("initialize native feature stand writes")
	}
	stand, err := newAPIStandHandler(parts, pool, nil, writer, settings.APIStand{
		Settings:     parts.Settings,
		PublicOrigin: "http://127.0.0.1",
		GitHubRepo:   "%",
	})
	if err != nil {
		t.Fatal("construct native feature stand")
	}
	server := httptest.NewServer(stand)
	t.Cleanup(server.Close)
	serverURL, err := url.Parse(server.URL)
	if err != nil || serverURL.Hostname() != "127.0.0.1" {
		t.Fatal("feature harness must use an IPv4 loopback server")
	}

	panelRoot := featurePanelRoot(t)
	featureRoot := t.TempDir()
	featureDir := filepath.Join(featureRoot, "access")
	if err := os.MkdirAll(featureDir, 0o755); err != nil {
		t.Fatal("create temporary feature tree")
	}
	loginPath := filepath.Join(panelRoot, "features", "access", "login.feature")
	login, err := os.ReadFile(loginPath)
	if err != nil {
		t.Fatal("read login.feature")
	}
	if err := os.WriteFile(filepath.Join(featureDir, "login.feature"), login, 0o600); err != nil {
		t.Fatal("copy login.feature into temporary tree")
	}

	featuresBinary := filepath.Join(t.TempDir(), "features.test.exe")
	compileCtx, compileCancel := context.WithTimeout(ctx, 75*time.Second)
	defer compileCancel()
	compile := exec.CommandContext(compileCtx, "go", "test", "-c", "-o", featuresBinary, "./features")
	compile.Dir = panelRoot
	compile.Env = append(os.Environ(), "GOPROXY=off", "GOSUMDB=off")
	compile.Stdout = io.Discard
	compile.Stderr = io.Discard
	if err := compile.Run(); err != nil {
		t.Fatalf("compile features.test: %v", err)
	}

	runCtx, runCancel := context.WithTimeout(ctx, 30*time.Second)
	defer runCancel()
	run := exec.CommandContext(runCtx, featuresBinary, "-test.run", "^TestScenarios$", "-test.v")
	run.Dir = featureRoot
	run.Env = featureHarnessEnv(server.URL, username, password, filepath.Join(featureRoot, "synth-agent"))
	var output bytes.Buffer
	run.Stdout = &output
	run.Stderr = &output
	if err := run.Run(); err != nil {
		t.Fatalf("login.feature harness failed: %v", err)
	}
	if !strings.Contains(output.String(), "--- PASS: TestScenarios") || !strings.Contains(output.String(), "верный пароль пускает") || strings.Contains(output.String(), "SKIP") {
		t.Fatal("login.feature harness did not report the expected scenario without a skip")
	}
}

func featurePanelRoot(t *testing.T) string {
	t.Helper()
	_, source, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("resolve features harness source")
	}
	return filepath.Clean(filepath.Join(filepath.Dir(source), "..", ".."))
}

func shortRandomHex(t *testing.T) string {
	t.Helper()
	b := make([]byte, 6)
	if _, err := rand.Read(b); err != nil {
		t.Fatal("generate synthetic feature value")
	}
	return hex.EncodeToString(b)
}

func featureHarnessEnv(panelURL, username, password, synthAgent string) []string {
	env := make([]string, 0, 8)
	for _, key := range []string{"PATH", "SystemRoot", "TEMP", "TMP", "USERPROFILE", "LOCALAPPDATA"} {
		if value, ok := os.LookupEnv(key); ok {
			env = append(env, key+"="+value)
		}
	}
	env = append(env,
		"PANEL_URL="+panelURL,
		"PANEL_ADMIN_USER="+username,
		"PANEL_ADMIN_PASSWORD="+password,
		"SYNTH_AGENT="+synthAgent,
		"FEATURES_REQUIRED=1",
	)
	return env
}
