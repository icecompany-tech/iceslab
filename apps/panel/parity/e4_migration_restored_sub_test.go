package parity_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"reflect"
	"strconv"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/app"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/settings"
	"github.com/jackc/pgx/v5/pgxpool"
)

// t2713CheckRestoredSub runs the real API and subscription processes against
// one pg_restore copy. It deliberately does not use f's API, database, or
// clients: f is only the already-verified fixture context and source pool.
func t2713CheckRestoredSub(t *testing.T, f productAccessOperator, pool *pgxpool.Pool, userA, userB uuid.UUID, tokenA, tokenB, allowedA, deniedA, phone string) {
	if f.pool == nil || f.ctx == nil || pool == nil {
		t.Fatal("restored subscription fixture is missing its isolated pools")
	}
	source := f.pool.Config().ConnConfig
	target := pool.Config().ConnConfig
	if source == nil || target == nil || source.Database != "iceslab_product_access_test" ||
		(target.Database != "iceslab_t27_before" && target.Database != "iceslab_t27_after") ||
		source.Host != "127.0.0.1" || target.Host != source.Host || target.Port != source.Port ||
		target.User != source.User || target.Password != source.Password ||
		!reflect.DeepEqual(target.TLSConfig, source.TLSConfig) ||
		!reflect.DeepEqual(target.Fallbacks, source.Fallbacks) ||
		!reflect.DeepEqual(target.RuntimeParams, source.RuntimeParams) ||
		target.ConnectTimeout != source.ConnectTimeout || target.DefaultQueryExecMode != source.DefaultQueryExecMode {
		t.Fatal("restored subscription pool is not the same private PostgreSQL endpoint")
	}
	if userA == uuid.Nil || userB == uuid.Nil || userA == userB || tokenA == "" || tokenB == "" || tokenA == tokenB ||
		allowedA == "" || deniedA == "" || allowedA == deniedA || phone == "" {
		t.Fatal("invalid restored subscription fixture identity")
	}

	checkCtx, checkCancel := context.WithTimeout(f.ctx, 10*time.Second)
	defer checkCancel()
	var isolated bool
	if err := pool.QueryRow(checkCtx, `SELECT COALESCE(current_database()=$1
		AND inet_server_addr()='127.0.0.1'::inet
		AND inet_client_addr()='127.0.0.1'::inet
		AND inet_server_port()=$2 AND current_user=$3
		AND current_setting('server_version_num')::int / 10000 = 16, false)`,
		target.Database, int(target.Port), target.User).Scan(&isolated); err != nil || !isolated {
		t.Fatal("restored subscription target is not the private PostgreSQL 16 copy")
	}
	targetDSN := (&url.URL{Scheme: "postgres", Host: net.JoinHostPort(target.Host, strconv.Itoa(int(target.Port))), Path: "/" + target.Database}).String()

	cache := miniredis.RunT(t)
	defer cache.Close()
	serverCert, clientCert := e4SubscriptionTLS(t)
	apiListen := e4FreeAddress(t)
	snapshotListen := e4FreeAddress(t)
	subListen := e4FreeAddress(t)
	if apiListen == snapshotListen || apiListen == subListen || snapshotListen == subListen {
		t.Fatal("restored runtime listeners collided")
	}
	origin := "http://" + apiListen
	env := map[string]string{
		"ICESLAB_STAND_LISTEN":                    apiListen,
		"ICESLAB_STAND_DATABASE_URL":              targetDSN,
		"ICESLAB_STAND_REDIS_URL":                 "redis://" + cache.Addr(),
		"ICESLAB_STAND_JWT_SECRET":                uuid.NewString(),
		"ICESLAB_STAND_PUBLIC_URL":                origin,
		"ICESLAB_STAND_NODE_ENV":                  "test",
		"ICESLAB_STAND_API_SNAPSHOT_LISTEN":       snapshotListen,
		"ICESLAB_STAND_API_SNAPSHOT_TLS_CERT":     serverCert.cert,
		"ICESLAB_STAND_API_SNAPSHOT_TLS_KEY":      serverCert.key,
		"ICESLAB_STAND_API_SNAPSHOT_CLIENT_CA":    serverCert.ca,
		"ICESLAB_STAND_API_SNAPSHOT_EVERY_SEC":    "1",
		"ICESLAB_STAND_HWID_MAX_DEVICES_PER_USER": "1000",
	}
	cfg, err := settings.APIStandFromEnv(func(key string) (string, bool) { value, ok := env[key]; return value, ok })
	if err != nil {
		t.Fatal("invalid restored API stand configuration")
	}
	subCfg := settings.Sub{
		RequireProductAccess: true,
		JournalCapacity:      100,
		TrustProxyHops:       0,
		RateLimitIP:          1000,
		RateLimitToken:       1000,
		Listen:               subListen,
		SnapshotURL:          "https://" + snapshotListen + "/snapshot",
		CertFile:             clientCert.cert,
		KeyFile:              clientCert.key,
		CAFile:               clientCert.ca,
		PublicOrigin:         "http://" + subListen,
		PathPrefix:           "/sub",
	}

	runCtx, cancel := context.WithCancel(f.ctx)
	defer cancel()
	apiDone := make(chan error, 1)
	subDone := make(chan error, 1)
	apiStarted, subStarted := true, false
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	go func() { apiDone <- app.RunAPIStand(runCtx, cfg, settings.Notifications{}, "t2713-restored-api", log) }()
	defer func() {
		cancel()
		wait := func(done <-chan error, started bool, label string) {
			if !started {
				return
			}
			select {
			case runErr := <-done:
				if runErr != nil && !errors.Is(runErr, context.Canceled) && !errors.Is(runErr, context.DeadlineExceeded) {
					t.Errorf("restored %s did not stop cleanly", label)
				}
			case <-time.After(10 * time.Second):
				t.Errorf("restored %s did not stop", label)
			}
		}
		wait(subDone, subStarted, "subscription")
		wait(apiDone, apiStarted, "API")
	}()

	waitLive := func(addr string) {
		deadline := time.Now().Add(10 * time.Second)
		client := &http.Client{Timeout: 500 * time.Millisecond}
		defer client.CloseIdleConnections()
		for time.Now().Before(deadline) {
			req, requestErr := http.NewRequestWithContext(runCtx, http.MethodGet, "http://"+addr+"/-/live", nil)
			if requestErr == nil {
				resp, requestErr := client.Do(req)
				if requestErr == nil {
					_ = resp.Body.Close()
					if resp.StatusCode == http.StatusOK {
						return
					}
				}
			}
			select {
			case <-runCtx.Done():
				t.Fatal("restored runtime stopped before readiness")
			case <-time.After(50 * time.Millisecond):
			}
		}
		t.Fatal("restored runtime did not become live")
	}
	waitLive(apiListen)
	go func() { subDone <- app.RunSub(runCtx, subCfg, "t2713-restored-sub", log) }()
	subStarted = true
	waitLive(subListen)
	deadline := time.Now().Add(10 * time.Second)
	liveClient := &http.Client{Timeout: 500 * time.Millisecond}
	defer liveClient.CloseIdleConnections()
	for time.Now().Before(deadline) {
		req, requestErr := http.NewRequestWithContext(runCtx, http.MethodGet, "http://"+subListen+"/-/live", nil)
		fresh := false
		if requestErr == nil {
			resp, doErr := liveClient.Do(req)
			if doErr == nil {
				var live struct {
					Status    string `json:"status"`
					Snapshot  string `json:"snapshot"`
					CheckedAt string `json:"checkedAt"`
					ExpiresAt string `json:"expiresAt"`
					Alarm     string `json:"alarm"`
				}
				decodeErr := json.NewDecoder(resp.Body).Decode(&live)
				_ = resp.Body.Close()
				checkedAt, checkedErr := time.Parse(time.RFC3339Nano, live.CheckedAt)
				expiresAt, expiresErr := time.Parse(time.RFC3339Nano, live.ExpiresAt)
				now := time.Now().UTC()
				fresh = resp.StatusCode == http.StatusOK && decodeErr == nil && live.Status == "ok" && live.Snapshot != "" && live.Alarm == "" &&
					checkedErr == nil && !checkedAt.After(now) && expiresErr == nil && expiresAt.After(now)
			}
		}
		if fresh {
			break
		}
		select {
		case <-runCtx.Done():
			t.Fatal("restored subscription freshness context ended")
		case <-time.After(50 * time.Millisecond):
		}
	}
	if time.Now().After(deadline) {
		t.Fatal("restored subscription snapshot did not become fresh")
	}

	subClient := &http.Client{Timeout: 4 * time.Second}
	defer subClient.CloseIdleConnections()
	runtimeOperator := productAccessOperator{ctx: runCtx, client: subClient, sub: subCfg}
	request := func(token, hwid string) (int, string, string) {
		result := t275Subscription(t, runtimeOperator, token, hwid, "Happ/2.0")
		return result.status, result.body, result.gauge
	}
	status, body, gauge := request(tokenA, deniedA)
	if status != http.StatusForbidden {
		t.Fatal("restored subscription first denied HWID returned the wrong status")
	}
	if gauge != "1/1" {
		t.Fatal("restored subscription first denied HWID returned the wrong gauge")
	}
	if !t275HWIDLimitBody(body) {
		t.Fatal("restored subscription first denied HWID returned the wrong limit body")
	}
	status, body, gauge = request(tokenA, allowedA)
	if status != http.StatusOK || gauge != "1/1" || !t275RawHasOwner(body, userA, []string{"443", "444"}) {
		t.Fatal("restored subscription did not return user A's exact RAW")
	}
	status, body, gauge = request(tokenB, phone)
	if status != http.StatusOK || gauge != "1/1" || !t275RawHasOwner(body, userB, []string{"444"}) {
		t.Fatal("restored subscription did not return user B's exact RAW")
	}
}
