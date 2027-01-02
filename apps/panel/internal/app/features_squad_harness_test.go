package app

import (
	"bytes"
	"context"
	"errors"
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
	"github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/membership"
)

// TestPanelFeaturesSquadNarrowing runs the real synth-agent and scheduler for
// the single subscriber scenario. It is opt-in and loopback-only like the login
// harness; the feature binary is built locally rather than supplied by env.
func runAgentFeature(t *testing.T, featureFile string, traffic, refusal bool, expected ...string) {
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
	// The native api-stand migrations must be applied before this harness; the
	// fixture deliberately does not create or alter production tables itself.
	if err := schema.Up(setupCtx, dsn); err != nil {
		t.Fatal("apply stand migrations to the dedicated features database")
	}
	var nodes, jobs int
	if err := pool.QueryRow(setupCtx, "SELECT count(*) FROM nodes").Scan(&nodes); err != nil {
		t.Fatal("check fresh feature nodes")
	}
	if err := pool.QueryRow(setupCtx, "SELECT count(*) FROM panel.river_job").Scan(&jobs); err != nil {
		t.Fatal("check fresh feature jobs")
	}
	if nodes != 0 || jobs != 0 {
		t.Fatalf("feature database is not fresh: nodes=%d jobs=%d", nodes, jobs)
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
	parts := Parts{Version: "features-squad-harness", Redis: redisClient, Client: clientip.New(1), Gates: gate.NewStore(redisClient), Logger: logger,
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
	subscription := featureSubscriptionHandler(t, pool)
	if refusal {
		limited := limitSubscription(featureRefusalSubscriptionHandler(t, pool, parts.Settings.Snapshot.HWIDMaxDevices), "/sub", 120, 30, time.Now)
		// The loopback Godog client represents one trusted edge hop.
		subscription = subscriptionPeer(limited, 1)
	}
	mux.Handle("/sub/", subscription)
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
	if traffic {
		workerCtx, workerCancel := context.WithCancel(ctx)
		workerDone := make(chan error, 1)
		go func() { workerDone <- membership.Run(workerCtx, pool, logger) }()
		t.Cleanup(func() {
			workerCancel()
			select {
			case workerErr := <-workerDone:
				if workerErr != nil && !errors.Is(workerErr, context.Canceled) {
					t.Error("membership worker failed: FEATURE_MEMBERSHIP_WORKER")
				}
			case <-time.After(20 * time.Second):
				t.Error("membership worker did not stop")
			}
		})
		startFeatureTraffic(t, ctx, pool, writer, logger)
	}

	panelRoot := featurePanelRoot(t)
	repoRoot := filepath.Clean(filepath.Join(panelRoot, "..", ".."))
	featureRoot := t.TempDir()
	featureTarget := filepath.Join(featureRoot, featureFile)
	if err := os.MkdirAll(filepath.Dir(featureTarget), 0o755); err != nil {
		t.Fatal("create temporary feature tree")
	}
	feature, err := os.ReadFile(filepath.Join(panelRoot, "features", featureFile))
	if err != nil {
		t.Fatal("read feature file")
	}
	if err := os.WriteFile(featureTarget, feature, 0o600); err != nil {
		t.Fatal("copy feature file")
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

	runCtx, runCancel := context.WithTimeout(ctx, 270*time.Second)
	defer runCancel()
	run := exec.CommandContext(runCtx, featuresBinary, "-test.run", "^TestScenarios$", "-test.v")
	run.Dir = featureRoot
	run.Env = featureHarnessEnv(server.URL, username, password, agentBinary)
	var output bytes.Buffer
	run.Stdout, run.Stderr = &output, &output
	if err := run.Run(); err != nil {
		t.Fatalf("%s harness failed: %s", featureFile, classifyFeatureFailure(output.String()))
	}
	if !strings.Contains(output.String(), "--- PASS: TestScenarios") || strings.Contains(output.String(), "SKIP") {
		t.Fatalf("%s harness did not report the expected scenario without a skip", featureFile)
	}
	if traffic {
		assertTrafficReceipts(t, pool)
	}
	for _, name := range expected {
		if !strings.Contains(output.String(), name) {
			t.Fatalf("%s harness did not report scenario %q", featureFile, name)
		}
	}
}

func classifyFeatureFailure(output string) string {
	nodeAddressConflict, listenerInUse, adapterFailed := false, false, false
	for line := range strings.SplitSeq(output, "\n") {
		if _, conflict, found := strings.Cut(line, "POST /api/nodes: 409 "); found &&
			strings.Contains(conflict, `"error":"CONFLICT"`) &&
			strings.Contains(conflict, `"message":"Node with address \"`) &&
			strings.Contains(conflict, `\" already exists"`) {
			nodeAddressConflict = true
		}
		_, listener, freePort := strings.Cut(line, "free port: listen ")
		if !freePort {
			listener, _ = strings.CutPrefix(strings.TrimSpace(line), "listen ")
			if strings.Contains(line, `"msg":"synth-agent stopped"`) {
				_, listener, _ = strings.Cut(line, ": listen ")
			}
		}
		network, listener, _ := strings.Cut(listener, " ")
		if network == "tcp" || network == "tcp4" || network == "tcp6" {
			_, reason, _ := strings.Cut(listener, ": bind: ")
			reason, _, _ = strings.Cut(reason, "\"")
			reason, _, _ = strings.Cut(reason, "\x1b")
			switch strings.TrimSpace(reason) {
			case "address already in use", "Only one usage of each socket address (protocol/network address/port) is normally permitted.":
				listenerInUse = true
			}
		}
		adapterFailed = adapterFailed ||
			strings.Contains(line, `"msg":"adapter getStats failed"`) ||
			strings.Contains(line, `"msg":"adapter addUser failed"`)
	}
	switch {
	case nodeAddressConflict:
		return "FEATURE_NODE_ADDRESS_CONFLICT"
	case listenerInUse:
		return "FEATURE_LISTENER_IN_USE"
	// The scenario itself contains "Subscription is disabled". Match
	// the actual polling error before checking any quoted step text.
	case strings.Contains(output, "waiting for readmission and a new poll"):
		return "FEATURE_READMISSION_OR_POLL"
	case strings.Contains(output, "the panel has not polled"):
		return "FEATURE_STATS_OR_ADD"
	case strings.Contains(output, "never reached node"):
		return "FEATURE_NODE_NEVER_REACHED"
	case strings.Contains(output, "is still on node"):
		return "FEATURE_NODE_STILL_ON"
	case strings.Contains(output, "subscription:") || strings.Contains(output, "Subscription is"):
		return "FEATURE_SUBSCRIPTION_REFUSED"
	case adapterFailed:
		return "FEATURE_STATS_OR_ADD"
	case strings.Contains(output, "plain") || strings.Contains(output, "raw") || strings.Contains(output, "clash") || strings.Contains(output, "mihomo") || strings.Contains(output, "stash") || strings.Contains(output, "singbox") || strings.Contains(output, "xrayjson"):
		return "FEATURE_FORMAT_RESPONSE"
	case strings.Contains(output, "Subscription-Userinfo") || strings.Contains(output, "Profile-Update-Interval"):
		return "FEATURE_FORMAT_HEADERS"
	case strings.Contains(output, "browser") || strings.Contains(output, "page"):
		return "FEATURE_FORMAT_BROWSER"
	default:
		return "FEATURE_RUN_FAILED"
	}
}

func TestPanelFeaturesSquadNarrowing(t *testing.T) {
	runAgentFeature(t, filepath.Join("subscribers", "squad-narrowing.feature"), false, false, "юзер в скваде с выбранными хостами")
}

func TestPanelFeaturesTrafficLimit(t *testing.T) {
	runAgentFeature(t, filepath.Join("subscribers", "traffic-limit.feature"), true, false, "юзер упёрся в лимит")
}

func TestPanelFeaturesSubscriptionFormats(t *testing.T) {
	runAgentFeature(t, filepath.Join("delivery", "subscription-formats.feature"), false, false,
		"каждый формат отдаёт хост юзера в своём виде",
		"ответ несёт расход, лимит и срок для клиента",
		"браузеру подписка отвечает страницей")
}

func TestPanelFeaturesSubscriptionRefusals(t *testing.T) {
	runAgentFeature(t, filepath.Join("delivery", "subscription-refusals.feature"), false, true,
		"запрос, который подписка не понимает",
		"ссылки, которой нет, подписка не знает",
		"выключенный юзер получает отказ словами",
		"отозванная ссылка получает отказ словами",
		"юзер с вышедшим сроком получает отказ словами",
		"устройство сверх лимита получает отказ словами",
		"адрес, который перебирает ссылки, получает отказ словами")
}
