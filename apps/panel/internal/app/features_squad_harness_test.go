package app

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/redis/go-redis/v9"
	"golang.org/x/crypto/bcrypt"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/access/auth"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/contract"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/clientip"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/gate"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/schema"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/settings"
)

// TestPanelFeaturesSquadNarrowing runs the real synth-agent and scheduler for
// the single subscriber scenario. It is opt-in and loopback-only like the login
// harness; the feature binary is built locally rather than supplied by env.
func TestPanelFeaturesSquadNarrowing(t *testing.T) {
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
	username := "features-squad-admin-" + shortRandomHex(t)
	password := "feature-squad-password-" + shortRandomHex(t)
	hash, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.MinCost)
	if err != nil {
		t.Fatal("hash synthetic feature password")
	}
	if _, err := pool.Exec(ctx, "INSERT INTO admin_users(id,username,password_hash,updated_at) VALUES($1,$2,$3,now())", adminID, username, string(hash)); err != nil {
		t.Fatal("seed synthetic feature admin")
	}
	t.Cleanup(func() { _, _ = pool.Exec(context.Background(), "DELETE FROM admin_users WHERE id=$1", adminID) })

	secret := uuid.NewString()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	parts := Parts{Version: "features-squad-harness", Redis: redisClient, Client: clientip.New(0), Gates: gate.NewStore(redisClient), Logger: logger,
		Settings: settings.Settings{JWTSecret: []byte(secret), Snapshot: settings.SnapshotListener{HWIDMaxDevices: 1000}},
		Auth:     auth.NewVerifier([]byte(secret), auth.NewDBStore(pool, redisClient), kernel.SystemClock{}, nil)}
	writer, err := newUserManagementWriter(pool, settings.Notifications{}, logger)
	if err != nil {
		t.Fatal("initialize native feature stand writes")
	}
	transport := contract.NewUserTransport(contract.NewNodes(pool))
	t.Cleanup(transport.CloseIdleConnections)
	stand, err := newAPIStandHandler(parts, pool, transport, writer, settings.APIStand{Settings: parts.Settings, PublicOrigin: "http://127.0.0.1", PanelOrigin: "https://127.0.0.1", PanelPublicIP: "127.0.0.1", GitHubRepo: "%"})
	if err != nil {
		t.Fatal("construct native feature stand")
	}
	mux := http.NewServeMux()
	mux.Handle("/sub/", featureSubscriptionHandler(t, pool))
	mux.Handle("/", stand)
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	serverURL, err := url.Parse(server.URL)
	if err != nil || serverURL.Hostname() != "127.0.0.1" {
		t.Fatal("feature harness must use an IPv4 loopback server")
	}

	// The feature harness deliberately runs only the штатный health poll path.
	// Other stand schedules (release/geo imports and maintenance) are excluded so
	// this loop cannot make an external request while the fixture is isolated.
	healthCtx, healthCancel := context.WithCancel(ctx)
	healthRuntime := &standScheduleRuntime{pool: pool, writers: writer, nodes: contract.NewNodes(pool), logger: logger}
	healthDone := make(chan struct{})
	t.Cleanup(func() {
		healthCancel()
		select {
		case <-healthDone:
		case <-time.After(15 * time.Second):
			t.Error("stand health poll did not stop")
		}
	})
	go func() {
		defer close(healthDone)
		ticker := time.NewTicker(time.Second)
		defer ticker.Stop()
		for {
			if nodes, err := healthRuntime.nodes.PollNodes(healthCtx); err == nil {
				for _, node := range nodes {
					host, _, splitErr := net.SplitHostPort(node.Address)
					if splitErr != nil || host != "127.0.0.1" {
						continue
					}
					_ = healthRuntime.RunNodeHealth(healthCtx, node.ID)
				}
			}
			select {
			case <-healthCtx.Done():
				return
			case <-ticker.C:
			}
		}
	}()

	panelRoot := featurePanelRoot(t)
	repoRoot := filepath.Clean(filepath.Join(panelRoot, "..", ".."))
	featureRoot := t.TempDir()
	featureDir := filepath.Join(featureRoot, "subscribers")
	if err := os.MkdirAll(featureDir, 0o755); err != nil {
		t.Fatal("create temporary feature tree")
	}
	feature, err := os.ReadFile(filepath.Join(panelRoot, "features", "subscribers", "squad-narrowing.feature"))
	if err != nil {
		t.Fatal("read squad-narrowing.feature")
	}
	if err := os.WriteFile(filepath.Join(featureDir, "squad-narrowing.feature"), feature, 0o600); err != nil {
		t.Fatal("copy squad-narrowing.feature")
	}

	agentBinary := filepath.Join(t.TempDir(), "synth-agent.exe")
	buildCtx, buildCancel := context.WithTimeout(ctx, 120*time.Second)
	defer buildCancel()
	build := exec.CommandContext(buildCtx, "go", "build", "-o", agentBinary, "./cmd/synth-agent")
	build.Dir = filepath.Join(repoRoot, "apps", "node")
	build.Env = append(os.Environ(), "GOPROXY=off", "GOSUMDB=off")
	build.Stdout, build.Stderr = io.Discard, io.Discard
	if err := build.Run(); err != nil {
		t.Fatalf("compile local synth-agent: %v", err)
	}
	featuresBinary := filepath.Join(t.TempDir(), "features.test.exe")
	compileCtx, compileCancel := context.WithTimeout(ctx, 90*time.Second)
	defer compileCancel()
	compile := exec.CommandContext(compileCtx, "go", "test", "-c", "-o", featuresBinary, "./features")
	compile.Dir = panelRoot
	compile.Env = append(os.Environ(), "GOPROXY=off", "GOSUMDB=off")
	compile.Stdout, compile.Stderr = io.Discard, io.Discard
	if err := compile.Run(); err != nil {
		t.Fatalf("compile features.test: %v", err)
	}

	runCtx, runCancel := context.WithTimeout(ctx, 240*time.Second)
	defer runCancel()
	run := exec.CommandContext(runCtx, featuresBinary, "-test.run", "^TestScenarios$", "-test.v")
	run.Dir = featureRoot
	run.Env = featureHarnessEnv(server.URL, username, password, agentBinary)
	var output bytes.Buffer
	run.Stdout, run.Stderr = &output, &output
	if err := run.Run(); err != nil {
		t.Fatalf("squad-narrowing.feature harness failed: %v", err)
	}
	if !strings.Contains(output.String(), "--- PASS: TestScenarios") || !strings.Contains(output.String(), "юзер в скваде с выбранными хостами") || strings.Contains(output.String(), "SKIP") {
		t.Fatal("squad-narrowing harness did not report the expected scenario without a skip")
	}
}
