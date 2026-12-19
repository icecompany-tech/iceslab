package statspoll

import (
	"errors"
	"github.com/google/uuid"
	meter "github.com/icecompany-tech/iceslab/apps/panel/internal/metering/contract"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"os"
	"testing"
	"time"
)

func TestInvalidCounterSnapshots(t *testing.T) {
	for _, raw := range []string{`{}`, `{"total":[1]}`, `{"total":[1,2,3]}`, `{"total":[1,null]}`, `{"total":[1,-2]}`, `{"total":[1,9223372036854775808]}`, `{"cores":{"xray":{"xray":[1]}}}`, `{"cores":{"xray":null}}`, `{"total":[1,2],"unknown":true}`} {
		if _, err := decodeCounters(uuid.New(), []byte(raw)); err == nil {
			t.Errorf("accepted invalid snapshot %s", raw)
		}
	}
}

func TestCommittedPollAndReset(t *testing.T) {
	d := os.Getenv("STATSPOLL_TEST_DATABASE_URL")
	if d == "" {
		t.Skip("requires isolated migrated PostgreSQL")
	}
	ctx := t.Context()
	db, e := pgxpool.New(ctx, d)
	if e != nil {
		t.Fatal("open isolated postgres")
	}
	defer db.Close()
	id, n := uuid.New(), uuid.New()
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := db.Exec(ctx, q, args...); err != nil {
			t.Fatal("fixture SQL", err)
		}
	}
	exec("insert into nodes(id,name,address,heartbeat_secret,updated_at) values($1,$2,$3,$4,now())", n, n.String(), n.String()+".invalid", []byte("test"))
	defer func() {
		for _, tab := range []string{"node_user_usage_history", "node_user_traffic_snapshot", "node_usage_history", "node_minute_traffic", "panel.node_counter_snapshots"} {
			exec("delete from "+tab+" where node_id=$1", n)
		}
		exec("delete from users where id=$1", id)
		exec("delete from nodes where id=$1", n)
	}()
	exec("insert into users(id,short_id,username,subscription_token,hysteria_password,amneziawg_private_key,amneziawg_public_key,naive_password,xray_uuid,updated_at) values($1,$2,$3,$3,$3,$3,$3,$3,$1,now())", id, id.String()[:16], id.String())
	w := NewWriter(db)
	at := time.Date(2026, 1, 1, 23, 59, 45, 0, time.UTC)
	yes, no := true, false
	s := Sample{At: at, StartedAt: at, FinishedAt: at, Uptime: 100, MultiplierTenths: 5, Cumulative: true, Users: []User{{id, "xray", "xray", 100, 100, &yes}}, Cores: []Core{{"xray", "xray", 200, 200, true, false}}}
	claim := func() Claim {
		t.Helper()
		c, e := w.Claim(ctx, n, &s.At)
		if c == nil || e != nil {
			t.Fatal("claim", e)
		}
		return *c
	}
	var prev *State
	apply := func(c Claim, rollback bool) *State {
		t.Helper()
		tx, e := db.Begin(ctx)
		if e != nil {
			t.Fatal(e)
		}
		defer tx.Rollback(ctx)
		st, e := w.Apply(ctx, tx, c, s, prev)
		if e != nil {
			t.Fatal(e)
		}
		if !rollback {
			if e = tx.Commit(ctx); e != nil {
				t.Fatal(e)
			}
		}
		return st
	}
	c := claim()
	if dup, e := w.Claim(ctx, n, &s.At); dup != nil || e != nil {
		t.Fatal("concurrent lease")
	}
	prev = apply(c, false)
	s.At = s.At.Add(30 * time.Second)
	s.StartedAt = s.At
	s.FinishedAt = s.At
	s.Uptime += 30
	s.Users[0].BytesIn++
	s.Users[0].BytesOut++
	s.Users = append(s.Users, User{id, "hysteria", "hysteria", 1, 0, &no})
	s.Cores[0].BytesIn += 8
	s.Cores[0].BytesOut += 9
	c = claim()
	_ = apply(c, true)
	var count int
	if e = db.QueryRow(ctx, "select count(*) from user_traffic where user_id=$1", id).Scan(&count); e != nil || count != 0 {
		t.Fatal("rolled back bytes")
	}
	prev = apply(c, false)
	if apply(c, false) != nil {
		t.Fatal("replayed receipt")
	}
	check := func(q string, arg any, want int64) {
		t.Helper()
		var got int64
		if err := db.QueryRow(ctx, q, arg).Scan(&got); err != nil || got != want {
			t.Fatalf("got %d want %d (%v)", got, want, err)
		}
	}
	check("select used_traffic_bytes from user_traffic where user_id=$1", id, 2)
	check("select bytes_in+bytes_out from node_user_usage_history where user_id=$1 and date='2026-01-02'", id, 3)
	check("select upload_bytes+download_bytes from node_usage_history where node_id=$1", n, 17)
	check("select bytes from node_minute_traffic where node_id=$1", n, 2)
	if dup, e := w.Claim(ctx, n, &s.At); dup != nil || e != nil {
		t.Fatal("duplicate schedule")
	}
	s.At = s.At.Add(time.Minute)
	s.Users = []User{{id, "xray", "xray", 0, 102, &yes}}
	s.Cores = nil
	c = claim()
	tx, e := db.Begin(ctx)
	if e != nil {
		t.Fatal(e)
	}
	defer tx.Rollback(ctx)
	prior, e := meter.ResetTraffic(ctx, tx, id, s.At)
	if e != nil || prior != 2 {
		t.Fatal("reset prior", prior, e)
	}
	done := make(chan error, 1)
	go func() {
		done <- pgx.BeginFunc(ctx, db, func(t2 pgx.Tx) error {
			v, err := w.Apply(ctx, t2, c, s, prev)
			if v == nil && err == nil {
				return errors.New("lost receipt")
			}
			return err
		})
	}()
	select {
	case <-done:
		t.Fatal("poll bypassed reset row lock")
	case <-time.After(75 * time.Millisecond):
	}
	if e = tx.Commit(ctx); e != nil {
		t.Fatal(e)
	}
	if e = <-done; e != nil {
		t.Fatal(e)
	}
	check("select used_traffic_bytes from user_traffic where user_id=$1", id, 1)
	check("select lifetime_traffic_bytes from user_traffic where user_id=$1", id, 3)
	s.At = s.At.Add(time.Minute)
	stale := claim()
	exec("update node_stats_poll_cursors set lease_until=now()-interval '1 second' where node_id=$1", n)
	fresh := claim()
	if apply(stale, false) != nil {
		t.Fatal("stale lease")
	}
	if e = w.Release(ctx, stale); e != nil {
		t.Fatal(e)
	}
	if apply(fresh, false) == nil {
		t.Fatal("new lease lost")
	}
	// Raw counters at a free node still record activity but never add billable usage.
	s.At = s.At.Add(time.Minute)
	s.Cumulative = false
	s.MultiplierTenths = 0
	s.Users = []User{{id, "", "", 8, 9, nil}, {id, "", "", 1<<40 + 1, 0, nil}}
	c = claim()
	prev = apply(c, false)
	check("select used_traffic_bytes from user_traffic where user_id=$1", id, 1)
	check("select sum(upload_bytes+download_bytes) from node_usage_history where node_id=$1", n, 34)
	// With no local state, the durable user baseline still prevents a lifetime spike.
	s.At = s.At.Add(time.Minute)
	s.Cumulative = true
	s.MultiplierTenths = 10
	s.Users = []User{{id, "xray", "xray", 4, 103, nil}}
	c = claim()
	prev = nil
	prev = apply(c, false)
	check("select used_traffic_bytes from user_traffic where user_id=$1", id, 6)
	// A new engine may report its entire lifetime. Only the delta adapter
	// bills immediately, even when both report the same user on this node.
	const snapshot = "select cum_in+cum_out from node_user_traffic_snapshot where user_id=$1 and protocol='xray' and engine='singbox'"
	const used = "select used_traffic_bytes from user_traffic where user_id=$1"
	const day = "select sum(bytes_in+bytes_out) from node_user_usage_history where user_id=$1"
	var before int64
	if err := db.QueryRow(ctx, day, id).Scan(&before); err != nil {
		t.Fatal(err)
	}
	nextPoll := func(rows ...User) {
		t.Helper()
		s.At = s.At.Add(time.Minute)
		s.StartedAt, s.FinishedAt = s.At, s.At
		s.Uptime += 60
		s.Users = rows
		receipt := claim()
		prev = apply(receipt, false)
		if prev == nil || apply(receipt, false) != nil {
			t.Fatal("poll not committed exactly once")
		}
	}
	other := User{id, "xray", "singbox", 8_794_155, 0, &yes}
	nextPoll(other, User{id, "hysteria", "hysteria", 3, 4, &no})
	check(snapshot, id, 8_794_155)
	check(used, id, 13)
	check(day, id, before+7)
	nextPoll() // A missing engine must not reset its durable counter.
	check(snapshot, id, 8_794_155)
	other.BytesIn += 101
	prev = nil // Losing the in-process state must not change what gets billed.
	nextPoll(other)
	check(used, id, 114)
	other.BytesIn = 12
	nextPoll(other)
	check(snapshot, id, 12)
	check(used, id, 114)
	other.BytesIn += 21
	nextPoll(other)
	check(used, id, 135)
	check(day, id, before+129)

	// Legacy mtg reports a node-wide Prometheus counter and zero user bytes.
	// A repeated scrape must not inflate node history or touch quota/presence.
	const hourly = "select sum(upload_bytes+download_bytes) from node_usage_history where node_id=$1"
	var beforeMTG int64
	var online time.Time
	if err := db.QueryRow(ctx, hourly, n).Scan(&beforeMTG); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRow(ctx, "select online_at from user_traffic where user_id=$1", id).Scan(&online); err != nil {
		t.Fatal(err)
	}
	s.Cumulative = false
	s.Cores = []Core{{Protocol: "mtproto", Engine: "mtproto", BytesIn: 9007199254740993, BytesOut: 500}}
	roster := User{UserID: id, Protocol: "mtproto", Engine: "mtproto", Cumulative: &no}
	nextPoll(roster)
	prev = nil
	nextPoll(roster)
	prev = nil
	s.Cores[0].NoData = true
	nextPoll(roster)
	s.Cores[0].NoData = false
	prev = nil
	check(hourly, n, beforeMTG)
	s.Cores[0].BytesIn += 7
	s.Cores[0].BytesOut += 9
	nextPoll(roster)
	check(hourly, n, beforeMTG+16)
	// A legacy writer can advance the public cursor without refreshing this snapshot.
	exec("update node_stats_poll_cursors set observation_id=$2 where node_id=$1", n, uuid.New())
	prev = nil
	s.Cores[0].BytesIn += 100
	nextPoll(roster)
	check(hourly, n, beforeMTG+16)
	prev = nil
	s.Cores[0].BytesOut += 11
	nextPoll(roster)
	check(hourly, n, beforeMTG+27)
	check(used, id, 135)
	check(day, id, before+129)
	var current time.Time
	if err := db.QueryRow(ctx, "select online_at from user_traffic where user_id=$1", id).Scan(&current); err != nil || !current.Equal(online) {
		t.Fatalf("mtg roster changed presence: before=%v after=%v err=%v", online, current, err)
	}

	// Older agents omit false on every user. An idle cumulative core can
	// set the global flag even when only Hysteria has users.
	s.Cumulative = true
	s.Cores = []Core{{Protocol: "xray", Engine: "xray", Cumulative: true}, {Protocol: "hysteria", Engine: "hysteria", BytesIn: 17, BytesOut: 5}}
	row := User{UserID: id, Protocol: "hysteria", Engine: "hysteria", BytesIn: 17, BytesOut: 5}
	nextPoll(row)
	check(used, id, 157)
	nextPoll(row)
	check(used, id, 179)
	check(day, id, before+173)
}
