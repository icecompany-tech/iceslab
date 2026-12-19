package app

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	fleet "github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/contract"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/settings"
)

// Run the node test binary in a separate process so no adapter state survives
// restart. Only the journal and the fixture identity cross the process boundary.
func startPollProcess(t *testing.T, ctx context.Context, dir string, user, node uuid.UUID, replay bool, fixture statsProcessFixture) (string, func()) {
	t.Helper()
	ready, stop := filepath.Join(dir, "ready"), filepath.Join(dir, "stop")
	cmd := exec.CommandContext(ctx, os.Getenv("ICESLAB_STATS_NODE_TEST"), "-test.run=^TestStatsDeliveryProcess$", "-test.timeout=75s")
	// The isolated container runs as postgres with a read-only working directory.
	cmd.Dir = dir
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	cmd.Env = []string{"HOME=" + dir, "PATH=" + os.Getenv("PATH"), "ICESLAB_STATS_FIXTURE_DIR=" + dir, "ICESLAB_STATS_USER=" + user.String(), "ICESLAB_STATS_NODE=" + node.String()}
	if fixture.binary == "" {
		cmd.Env = append(cmd.Env, "ICESLAB_STATS_SYNTHETIC=1")
	} else {
		cmd.Env = append(cmd.Env, fixture.binary+"="+os.Getenv(fixture.binary))
	}
	if fixture.mixed {
		cmd.Env = append(cmd.Env, "XRAY_BIN="+os.Getenv("XRAY_BIN"))
	}
	if fixture.secondEcho {
		cmd.Env = append(cmd.Env, "ICESLAB_STATS_SECOND_ECHO=1")
	}
	if replay {
		cmd.Env = append(cmd.Env, "ICESLAB_STATS_REPLAY=1")
	}
	if err := cmd.Start(); err != nil {
		t.Fatal("start stats fixture", err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait(); close(done) }()
	finish := sync.OnceFunc(func() {
		if err := os.WriteFile(stop, nil, 0600); err != nil {
			t.Error(err)
		}
		select {
		case err := <-done:
			if err != nil {
				t.Error("stats fixture failed", err)
			}
		case <-time.After(10 * time.Second):
			_ = cmd.Process.Kill()
			<-done
			t.Error("stats fixture did not stop")
		}
		for _, p := range []string{stop, ready} {
			if err := os.Remove(p); err != nil && !os.IsNotExist(err) {
				t.Error(err)
			}
		}
	})
	t.Cleanup(finish)
	for {
		if data, err := os.ReadFile(ready); err == nil {
			address := strings.TrimSpace(string(data))
			host, _, err := net.SplitHostPort(address)
			if err != nil || host != "127.0.0.1" {
				t.Fatal("expected loopback stats fixture")
			}
			return address, finish
		}
		select {
		case err := <-done:
			t.Fatal("stats fixture exited before ready", err)
		case <-ctx.Done():
			t.Fatal("stats fixture not ready")
		case <-time.After(40 * time.Millisecond):
		}
	}
}

type statsProcessFixture struct {
	binary, protocol, engine string
	secondEcho, mixed        bool
}

func TestPollStatsAgentRestart(t *testing.T) {
	testPollProcess(t, statsProcessFixture{protocol: "hysteria", engine: "hysteria"})
}
func TestPollStatsHysteriaRestart(t *testing.T) {
	testPollProcess(t, statsProcessFixture{binary: "HYSTERIA_BIN", protocol: "hysteria", engine: "hysteria"})
}
func TestPollStatsShadowsocksRestart(t *testing.T) {
	testPollProcess(t, statsProcessFixture{binary: "XRAY_BIN", protocol: "shadowsocks", engine: "xray"})
}

func testPollProcess(t *testing.T, fixture statsProcessFixture) {
	t.Helper()
	if os.Getenv("ICESLAB_STATS_NODE_TEST") == "" || (fixture.binary != "" && os.Getenv(fixture.binary) == "") {
		t.Skip("requires node test executable and the requested core")
	}
	ctx, db, user, node, server, client := newPollFixture(t)
	dir := pollIdentityDir(t, server)
	address, stop := startPollProcess(t, ctx, dir, user, node, false, fixture)
	n := fleet.PollNode{ID: node, Address: address, ConsumptionMultiplierTenths: 10}
	insertPollFixture(t, ctx, db, user, n)

	// Discard the first response without consuming the body or advancing the DB.
	c, err := subClient(client)
	if err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://"+address+"/stats", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("X-Iceslab-Stats-Ack", "initial")
	res, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = res.Body.Close()
	c.CloseIdleConnections()
	first := res.Header.Get("X-Iceslab-Stats-Id")
	if res.StatusCode != 200 || res.Header.Get("X-Iceslab-Stats-Delivery") != "journal-v1" || len(first) != 32 {
		t.Fatal("missing journaled response")
	}
	stop()
	journal := filepath.Join(dir, "inbounds.json.stats-pending")
	read := func() json.RawMessage {
		t.Helper()
		var b struct {
			ID   string
			Body json.RawMessage
		}
		data, err := os.ReadFile(journal)
		if err != nil || json.Unmarshal(data, &b) != nil || b.ID != first || len(b.Body) == 0 {
			t.Fatal("journal lost its observation")
		}
		return b.Body
	}
	var p fleet.PollStats
	if json.Unmarshal(read(), &p) != nil || len(p.Users) != 1 || p.Users[0].UserID != user.String() || p.Users[0].Protocol != fixture.protocol || p.Users[0].Engine != fixture.engine || p.Users[0].Cumulative == nil || *p.Users[0].Cumulative || p.Users[0].BytesIn <= 0 || p.Users[0].BytesOut <= 0 {
		t.Fatal("expected bidirectional delta for fixture user")
	}
	// Independent of the agent's report: one plaintext echo, or the fixed synthetic pair.
	const payloadBytes = int64(len("iceslab-stats-fixture-traffic"))
	wantIn, wantOut := payloadBytes, payloadBytes
	if fixture.binary == "" {
		wantIn, wantOut = 100, 20
	}
	if p.Users[0].BytesIn != wantIn || p.Users[0].BytesOut != wantOut {
		t.Fatalf("traffic in/out = %d/%d, want %d/%d", p.Users[0].BytesIn, p.Users[0].BytesOut, wantIn, wantOut)
	}
	want := wantIn + wantOut
	n.Address, stop = startPollProcess(t, ctx, dir, user, node, true, fixture)
	if _, err = db.Exec(ctx, "UPDATE nodes SET address=$2 WHERE id=$1", node, n.Address); err != nil {
		t.Fatal(err)
	}
	slot := time.Now().UTC().Truncate(time.Second)
	if _, err = db.Exec(ctx, "CREATE SEQUENCE replay_attempt; ALTER TABLE node_stats_poll_cursors ADD CONSTRAINT reject_replay CHECK (observation_id IS NULL OR nextval('replay_attempt') < 0)"); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if _, err := db.Exec(ctx, "ALTER TABLE node_stats_poll_cursors DROP CONSTRAINT IF EXISTS reject_replay; DROP SEQUENCE replay_attempt"); err != nil {
			t.Error(err)
		}
	}()
	err = pollTestRuntime(db).pollStats(ctx, n, slot)
	// A sequence increment survives rollback and proves FinishPoll reached the injected failure.
	if err == nil || string(read()) == "null" {
		t.Fatal("rejected write consumed the batch", err)
	}
	var ok bool
	if err = db.QueryRow(ctx, `SELECT (SELECT is_called FROM replay_attempt) AND observation_id IS NULL AND lease_token IS NULL
  AND NOT EXISTS (SELECT FROM user_traffic WHERE user_id=$2 AND used_traffic_bytes<>0)
  AND NOT EXISTS (SELECT FROM node_user_usage_history WHERE node_id=$1)
  FROM node_stats_poll_cursors WHERE node_id=$1`, node, user).Scan(&ok); err != nil || !ok {
		t.Fatal("failed write left traffic or lease", err)
	}
	if _, err = db.Exec(ctx, "ALTER TABLE node_stats_poll_cursors DROP CONSTRAINT reject_replay"); err != nil {
		t.Fatal(err)
	}
	if err = pollTestRuntime(db).pollStats(ctx, n, slot); err != nil {
		t.Fatal(err)
	}
	if string(read()) != "null" {
		t.Fatal("committed batch not confirmed")
	}
	stop()
	// A duplicate slot must not touch the now stopped agent.
	if err = pollTestRuntime(db).pollStats(ctx, n, slot); err != nil {
		t.Fatal(err)
	}
	var receipt uuid.UUID
	err = db.QueryRow(ctx, `SELECT observation_id,lease_token IS NULL
  AND (SELECT used_traffic_bytes=$3 AND lifetime_traffic_bytes=$3 FROM user_traffic WHERE user_id=$2)
  AND (SELECT sum(bytes_in)=$4::bigint AND sum(bytes_out)=$5::bigint FROM node_user_usage_history WHERE node_id=$1 AND user_id=$2)
  AND (SELECT sum(upload_bytes)=$4::bigint AND sum(download_bytes)=$5::bigint FROM node_usage_history WHERE node_id=$1)
  FROM node_stats_poll_cursors WHERE node_id=$1`, node, user, want, wantIn, wantOut).Scan(&receipt, &ok)
	if err != nil || !ok || hex.EncodeToString(receipt[:]) != first {
		t.Fatal("receipt or charged bytes mismatch", err)
	}
	t.Logf("replayed and committed %d bytes once", want)
}

func pollIdentityDir(t *testing.T, server settings.Sub) string {
	t.Helper()
	dir := t.TempDir()
	for name, src := range map[string]string{"ca.crt": server.CAFile, "server.crt": server.CertFile, "server.key": server.KeyFile} {
		data, err := os.ReadFile(src)
		if err != nil || os.WriteFile(filepath.Join(dir, name), data, 0600) != nil {
			t.Fatal("prepare node identity")
		}
	}
	return dir
}
