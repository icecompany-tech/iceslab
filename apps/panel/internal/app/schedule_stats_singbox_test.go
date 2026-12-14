package app

import (
	"encoding/hex"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/google/uuid"
	fleet "github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/contract"
)

// Keep the real core alive while losing one reply and all scheduler RAM.
func TestPollStatsSingboxRestart(t *testing.T) { testSingboxRestart(t, false) }

func TestPollStatsMixedShadowsocksRestart(t *testing.T) {
	if os.Getenv("XRAY_BIN") == "" {
		t.Skip("requires Xray")
	}
	testSingboxRestart(t, true)
}

func testSingboxRestart(t *testing.T, mixed bool) {
	t.Helper()
	if os.Getenv("ICESLAB_STATS_NODE_TEST") == "" || os.Getenv("SINGBOX_BIN") == "" {
		t.Skip("requires node fixture and sing-box")
	}
	ctx, db, user, node, server, client := newPollFixture(t)
	dir := pollIdentityDir(t, server)
	address, stop := startPollProcess(t, ctx, dir, user, node, false, statsProcessFixture{binary: "SINGBOX_BIN", mixed: mixed})
	n := fleet.PollNode{ID: node, Address: address, ConsumptionMultiplierTenths: 10}
	insertPollFixture(t, ctx, db, user, n)
	echo := func(i int) {
		t.Helper()
		marker := filepath.Join(dir, fmt.Sprintf("echo-%d", i))
		if err := os.WriteFile(marker, nil, 0600); err != nil {
			t.Fatal(err)
		}
		for deadline := time.Now().Add(18 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
			if _, err := os.Stat(marker + ".done"); err == nil {
				return
			}
		}
		t.Fatal("sing-box echo failed")
	}
	check := func(at time.Time, baseline, want int64) uuid.UUID {
		t.Helper()
		var receipt uuid.UUID
		var free bool
		var in, out, used, lifetime, dailyIn, dailyOut, hourIn, hourOut int64
		err := db.QueryRow(ctx, `SELECT c.observation_id,c.lease_token IS NULL AND c.lease_until IS NULL AND c.scheduled_at=$3,
 s.cum_in,s.cum_out,coalesce(t.used_traffic_bytes,0),coalesce(t.lifetime_traffic_bytes,0),
 coalesce((SELECT sum(bytes_in) FROM node_user_usage_history WHERE node_id=$1 AND user_id=$2),0),
 coalesce((SELECT sum(bytes_out) FROM node_user_usage_history WHERE node_id=$1 AND user_id=$2),0),
 coalesce((SELECT sum(upload_bytes) FROM node_usage_history WHERE node_id=$1),0),
 coalesce((SELECT sum(download_bytes) FROM node_usage_history WHERE node_id=$1),0)
 FROM node_stats_poll_cursors c JOIN node_user_traffic_snapshot s ON s.node_id=c.node_id
 LEFT JOIN user_traffic t ON t.user_id=s.user_id WHERE c.node_id=$1 AND s.user_id=$2 AND s.engine='singbox' AND s.protocol='shadowsocks'`, node, user, at).Scan(&receipt, &free, &in, &out, &used, &lifetime, &dailyIn, &dailyOut, &hourIn, &hourOut)
		if err != nil || !free || receipt == uuid.Nil || in != baseline || out != baseline || used != 2*want || lifetime != used || dailyIn != want || dailyOut != want || hourIn != want || hourOut != want {
			t.Fatalf("want %d each way, baseline %d/%d used %d lifetime %d daily %d/%d hourly %d/%d err=%v", want, in, out, used, lifetime, dailyIn, dailyOut, hourIn, hourOut, err)
		}
		return receipt
	}
	slot := time.Now().UTC().Truncate(time.Second)
	poll := func(at time.Time) {
		t.Helper()
		if err := pollTestRuntime(db).pollStats(ctx, n, at); err != nil {
			t.Fatal(err)
		}
	}
	poll(slot)
	first := check(slot, 0, 0)
	echo(1)
	c, err := subClient(client)
	if err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://"+address+"/stats", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("X-Iceslab-Stats-Ack", hex.EncodeToString(first[:]))
	res, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = res.Body.Close()
	c.CloseIdleConnections()
	lost := res.Header.Get("X-Iceslab-Stats-Id")
	if mixed && (len(lost) != 32 || res.Header.Get("X-Iceslab-Stats-Delivery") != "journal-v1") {
		t.Fatal("missing mixed delta journal")
	}
	if res.StatusCode != 200 || (!mixed && lost != "") || check(slot, 0, 0) != first {
		t.Fatal("lost reply advanced the cursor or returned unexpected delivery metadata")
	}
	echo(2)
	next := slot.Add(time.Minute)
	poll(next)
	const size = int64(len("iceslab-stats-fixture-traffic"))
	const baseline = 2 * size
	total := baseline
	if mixed {
		// Replay must contain only echo 1 (one sing-box and two Xray round trips).
		replay := check(next, size, 3*size)
		if replay == first || hex.EncodeToString(replay[:]) != lost {
			t.Fatal("mixed batch was not replayed")
		}
		first = replay
		next = next.Add(time.Minute)
		poll(next)
		total += 3 * size
	}
	second := check(next, baseline, total)
	if second == first {
		t.Fatal("receipt did not advance")
	}
	idle := next.Add(time.Minute)
	poll(idle)
	last := check(idle, baseline, total)
	stop()
	poll(idle)
	if last == second || check(idle, baseline, total) != last {
		t.Fatal("unexpected duplicate receipt")
	}
}
