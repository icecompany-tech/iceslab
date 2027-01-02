package app

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/snapshot"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/settings"
	"github.com/jackc/pgx/v5/pgxpool"
)

func TestRunSubDeviceJournal(t *testing.T) {
	dsn := os.Getenv("PANEL_SUB_RUNTIME_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("requires a freshly migrated loopback iceslab_sub_runtime_test")
	}
	u, err := url.Parse(dsn)
	if err != nil || (u.Scheme != "postgres" && u.Scheme != "postgresql") || u.Hostname() != "127.0.0.1" || u.Port() == "" || u.Path != "/iceslab_sub_runtime_test" || u.RawQuery != "sslmode=disable" || u.Fragment != "" {
		t.Fatal("invalid test database")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal("open database")
	}
	defer pool.Close()
	var fresh bool
	if err := pool.QueryRow(ctx, "select current_database()='iceslab_sub_runtime_test' and not exists(select from users)").Scan(&fresh); err != nil || !fresh {
		t.Fatal("expected fresh database")
	}
	id, token := uuid.New(), uuid.NewString()
	_, err = pool.Exec(ctx, `INSERT INTO users(id,short_id,username,subscription_token,hysteria_password,amneziawg_private_key,amneziawg_public_key,naive_password,xray_uuid,updated_at,hwid_device_limit) VALUES($1,$2,$3,$4,'test','test','test','test',$5,now(),1)`, id, id.String()[:8], "fixture-"+id.String()[:8], token, uuid.New())
	if err != nil {
		t.Fatal("seed synthetic subscriber")
	}
	defer func() {
		clean, stop := context.WithTimeout(context.Background(), 5*time.Second)
		defer stop()
		if _, err := pool.Exec(clean, "delete from users where id=$1", id); err != nil {
			t.Error("cleanup synthetic subscriber")
		}
	}()
	address := func() string {
		l, err := net.Listen("tcp4", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		defer l.Close()
		return l.Addr().String()
	}
	server, sub := deviceTestCredentials(t)
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	cfg := settings.SnapshotListener{Listen: address(), CertFile: server.CertFile, KeyFile: server.KeyFile, ClientCAFile: server.CAFile, Every: 200 * time.Millisecond, HWIDMaxDevices: 5}
	shutdown, err := startSnapshot(ctx, cfg, pool, logger, snapshot.NewPublisher(snapshotSource(pool), kernel.SystemClock{}))
	if err != nil {
		t.Fatal("start snapshot")
	}
	defer shutdown()
	sub.Listen = address()
	sub.SnapshotURL = "https://" + cfg.Listen + "/snapshot"
	start := func() func() {
		runCtx, stop := context.WithCancel(ctx)
		done := make(chan error, 1)
		go func() { done <- RunSub(runCtx, sub, "fixture", logger) }()
		return func() {
			stop()
			select {
			case err := <-done:
				if err != nil {
					t.Error("sub failed")
				}
			case <-time.After(15 * time.Second):
				t.Error("sub failed to stop")
			}
		}
	}
	stopSub := start()
	defer func() { stopSub() }()
	client := &http.Client{Transport: &http.Transport{}, Timeout: 4 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	defer client.CloseIdleConnections()
	var reason, code string
	get := func(device string) int {
		reason, code = "", ""
		req, err := http.NewRequestWithContext(ctx, "GET", "http://"+sub.Listen+"/sub/"+token+"/raw", nil)
		if err != nil {
			t.Fatal("construct subscription request")
		}
		req.Header.Set("X-Hwid", device)
		resp, err := client.Do(req)
		if err != nil {
			return 0
		}
		defer resp.Body.Close()
		if resp.StatusCode == 403 {
			var refusal struct{ Reason, Error string }
			if json.NewDecoder(io.LimitReader(resp.Body, 4096)).Decode(&refusal) == nil {
				reason, code = refusal.Reason, refusal.Error
			}
		}
		return resp.StatusCode
	}
	await := func(label string, check func() bool) {
		t.Helper()
		end := time.Now().Add(15 * time.Second)
		for time.Now().Before(end) {
			if check() {
				return
			}
			time.Sleep(100 * time.Millisecond)
		}
		t.Fatalf("timeout waiting for %s", label)
	}
	var status int
	await("first authorized request", func() bool { status = get("phone"); return status == 200 })
	if status = get("laptop"); status != 403 || code != "HWID_LIMIT" {
		t.Fatalf("second device status %d", status)
	}
	await("device enrollment and journal delivery", func() bool {
		var ok bool
		err := pool.QueryRow(ctx, `SELECT (SELECT count(*) FROM hwid_user_devices WHERE user_id=$1)=1 AND EXISTS(SELECT FROM hwid_user_devices WHERE user_id=$1 AND hwid='phone') AND EXISTS(SELECT FROM subscription_request_history WHERE user_id=$1 AND format='raw')`, id).Scan(&ok)
		if err != nil {
			t.Fatal("read device and history counts")
		}
		return ok
	})
	if _, err := pool.Exec(ctx, "UPDATE users SET sub_revoked_at=now() WHERE id=$1", id); err != nil {
		t.Fatal("revoke fixture")
	}
	await("revoked snapshot", func() bool { return get("phone") == 403 && reason == "REVOKED" })
	stopSub()
	stopSub = start()
	await("revoked snapshot after same-port restart", func() bool { return get("phone") == 403 && reason == "REVOKED" })
}

func TestSubOccupiedPort(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	server, sub := deviceTestCredentials(t)
	sub.Listen = ln.Addr().String()
	sub.SnapshotURL = "https://" + sub.Listen + "/snapshot"
	cfg := settings.SnapshotListener{Listen: sub.Listen, CertFile: server.CertFile, KeyFile: server.KeyFile, ClientCAFile: server.CAFile, Every: time.Second}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	if stop, err := startSnapshot(t.Context(), cfg, nil, logger, nil); err == nil {
		stop()
		t.Fatal("snapshot accepted occupied port")
	}
	if err := RunSub(t.Context(), sub, "fixture", logger); err == nil {
		t.Fatal("sub accepted occupied port")
	}
}
