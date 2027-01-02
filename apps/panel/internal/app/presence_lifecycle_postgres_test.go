package app

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	fleet "github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/contract"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
	metering "github.com/icecompany-tech/iceslab/apps/panel/internal/metering/contract"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/metering/contract/statspoll"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/users"
)

// TestPresenceLifecyclePostgres covers the two real writers of subscriber
// presence. A subscription device request touches only the HWID device, while
// a positive River/statspoll delta creates the traffic presence and node link.
func TestPresenceLifecyclePostgres(t *testing.T) {
	dsn := os.Getenv("PANEL_PRESENCE_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("requires a fresh migrated loopback iceslab_presence_test")
	}
	u, err := url.Parse(dsn)
	if err != nil || (u.Scheme != "postgres" && u.Scheme != "postgresql") || u.Hostname() != "127.0.0.1" || u.Port() == "" || u.Path != "/iceslab_presence_test" || u.RawQuery != "sslmode=disable" || u.Fragment != "" {
		t.Fatal("invalid test database")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
	defer cancel()
	db, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal("open test database")
	}
	// Register pool close first: t.Cleanup runs last-in-first-out, so the
	// synthetic rows below are removed while the pool is still usable.
	t.Cleanup(func() { db.Close() })
	var fresh bool
	if err := db.QueryRow(ctx, "SELECT NOT EXISTS (SELECT FROM users)").Scan(&fresh); err != nil || !fresh {
		t.Fatal("expected fresh migrated presence database")
	}

	base := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	cutoff := base.Add(5 * time.Minute)
	boundaryID, boundaryToken := seedPresenceUser(t, ctx, db, "boundary", 1)
	afterID, _ := seedPresenceUser(t, ctx, db, "after", 0)
	neverID, _ := seedPresenceUser(t, ctx, db, "never", 0)
	nodeID := uuid.New()
	if _, err := db.Exec(ctx, `INSERT INTO nodes(id,name,address,status,heartbeat_secret,updated_at)
		VALUES ($1,'presence-fixture','127.0.0.1','online',decode('00','hex'),$2)`, nodeID, base); err != nil {
		t.Fatal("seed node")
	}
	t.Cleanup(func() {
		cleanupCtx, stop := context.WithTimeout(context.Background(), 5*time.Second)
		defer stop()
		for _, table := range []string{"node_user_traffic_snapshot", "node_stats_poll_cursors", "node_minute_traffic", "node_usage_history", "node_user_usage_history", "panel.node_counter_snapshots"} {
			_, _ = db.Exec(cleanupCtx, "DELETE FROM "+table+" WHERE node_id=$1", nodeID)
		}
		for _, id := range []uuid.UUID{boundaryID, afterID, neverID} {
			_, _ = db.Exec(cleanupCtx, "DELETE FROM users WHERE id=$1", id)
		}
		_, _ = db.Exec(cleanupCtx, "DELETE FROM nodes WHERE id=$1", nodeID)
	})

	if _, err := db.Exec(ctx, `INSERT INTO user_traffic(user_id) VALUES ($1)`, boundaryID); err != nil {
		t.Fatal("seed boundary traffic row")
	}
	old := time.Now().UTC().Add(-time.Hour)
	if _, err := db.Exec(ctx, `INSERT INTO hwid_user_devices(user_id,hwid,first_seen_at,last_seen_at)
		VALUES ($1,'synthetic-presence-device',$2,$2)`, boundaryID, old); err != nil {
		t.Fatal("seed HWID device")
	}

	// The same handler used by the mTLS subscription authority must advance the
	// device timestamp without creating or changing traffic presence.
	device := deviceHandler(users.NewHWIDWriter(db), 5)
	callDevice := func() {
		t.Helper()
		payload, err := json.Marshal(devicePayload{UserID: boundaryID, TokenHash: users.TokenSHA256(boundaryToken), HWID: "synthetic-presence-device", Family: "fixture"})
		if err != nil {
			t.Fatal("encode device request")
		}
		req := httptest.NewRequest(http.MethodPost, devicePath, bytes.NewReader(payload))
		req.Header.Set("Content-Type", "application/json")
		res := httptest.NewRecorder()
		device.ServeHTTP(res, req)
		if res.Code != http.StatusOK {
			t.Fatalf("device request status %d", res.Code)
		}
	}
	callDevice()
	assertHWIDTouchOnly(t, ctx, db, boundaryID, old)
	if _, err := db.Exec(ctx, `UPDATE hwid_user_devices SET last_seen_at=$2 WHERE user_id=$1 AND hwid='synthetic-presence-device'`, boundaryID, old); err != nil {
		t.Fatal("rewind HWID fixture")
	}
	callDevice()
	assertHWIDTouchOnly(t, ctx, db, boundaryID, old)

	// A positive node observation is the only operation in this test allowed to
	// establish online_at and last_connected_node_id.
	poller := statspoll.NewWriter(db)
	at := base
	positive := statspoll.Sample{
		At: at, StartedAt: at, FinishedAt: at, MultiplierTenths: 10,
		Users: []statspoll.User{{UserID: boundaryID, BytesIn: 7, BytesOut: 3}},
	}
	applyPresenceSample(t, ctx, db, poller, nodeID, positive, nil)
	var onlineAt time.Time
	var lastNode *uuid.UUID
	if err := db.QueryRow(ctx, `SELECT online_at,last_connected_node_id FROM user_traffic WHERE user_id=$1`, boundaryID).Scan(&onlineAt, &lastNode); err != nil {
		t.Fatal("read positive presence")
	}
	if !onlineAt.Equal(base) || lastNode == nil || *lastNode != nodeID {
		t.Fatal("positive traffic did not establish presence and node link")
	}

	// A later zero delta must not move the online timestamp or node link.
	later := at.Add(time.Hour)
	zero := statspoll.Sample{
		At: later, StartedAt: later, FinishedAt: later, MultiplierTenths: 10,
		Users: []statspoll.User{{UserID: boundaryID, BytesIn: 0, BytesOut: 0}},
	}
	applyPresenceSample(t, ctx, db, poller, nodeID, zero, nil)
	var afterZero time.Time
	var zeroNode *uuid.UUID
	if err := db.QueryRow(ctx, `SELECT online_at,last_connected_node_id FROM user_traffic WHERE user_id=$1`, boundaryID).Scan(&afterZero, &zeroNode); err != nil {
		t.Fatal("read zero-delta presence")
	}
	if !afterZero.Equal(base) || zeroNode == nil || *zeroNode != nodeID {
		t.Fatal("zero traffic extended presence")
	}

	// Seed the strict-after side of the five-minute boundary and leave the third
	// user without a traffic row: the three roster filters must remain disjoint.
	if _, err := db.Exec(ctx, `INSERT INTO user_traffic(user_id,online_at) VALUES ($1,$2)`, afterID, cutoff.Add(time.Microsecond)); err != nil {
		t.Fatal("seed after-boundary presence")
	}
	nodes := fleet.NewNodes(db)
	reader := users.New(users.NewDBStore(db), users.NodeNamesFunc(nodes.UndeletedNames), presenceLifecycleDeps{}, metering.NewTraffic(db), presenceLifecycleDeps{}, kernel.FixedClock(cutoff))
	assertRosterFilter := func(label, online string, want []string) {
		t.Helper()
		page, err := reader.List(ctx, users.Filter{Page: 1, Limit: 20, Online: online, Sort: "username", Order: "asc"})
		if err != nil {
			t.Fatalf("%s filter: %v", label, err)
		}
		got := make([]string, 0, len(page.Users))
		for _, row := range page.Users {
			got = append(got, row.Username)
		}
		if !slices.Equal(got, want) || page.Total != len(want) {
			t.Fatalf("%s filter: got %v/%d, want %v/%d", label, got, page.Total, want, len(want))
		}
	}
	assertRosterFilter("online", "online", []string{"after"})
	assertRosterFilter("offline", "offline", []string{"boundary"})
	assertRosterFilter("never", "never", []string{"never"})
	page, err := reader.List(ctx, users.Filter{Page: 1, Limit: 20, Sort: "username", Order: "asc"})
	if err != nil {
		t.Fatal("roster before node retirement")
	}
	var boundaryBefore *users.User
	for i := range page.Users {
		if page.Users[i].Username == "boundary" {
			boundaryBefore = &page.Users[i]
		}
	}
	if boundaryBefore == nil || boundaryBefore.LastConnectedNodeID == nil || *boundaryBefore.LastConnectedNodeID != nodeID || boundaryBefore.LastConnectedNodeName == nil || *boundaryBefore.LastConnectedNodeName != "presence-fixture" {
		t.Fatal("active node name lookup was not projected")
	}

	tx, err := db.Begin(ctx)
	if err != nil {
		t.Fatal("begin node retirement")
	}
	if err := fleet.RetireLiveNode(ctx, tx, nodeID); err != nil {
		_ = tx.Rollback(ctx)
		t.Fatal("retire presence node")
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal("commit node retirement")
	}
	var retired, historicalLink bool
	if err := db.QueryRow(ctx, `SELECT n.deleted_at IS NOT NULL,
		 t.last_connected_node_id IS NOT NULL
		 FROM nodes n CROSS JOIN user_traffic t WHERE n.id=$1 AND t.user_id=$2`, nodeID, boundaryID).Scan(&retired, &historicalLink); err != nil {
		t.Fatal("read node retirement effect")
	}
	if !retired || !historicalLink {
		t.Fatal("node retirement did not preserve historical connection")
	}
	page, err = reader.List(ctx, users.Filter{Page: 1, Limit: 20, Sort: "username", Order: "asc"})
	if err != nil {
		t.Fatal("roster after node retirement")
	}
	var foundBoundary bool
	for _, row := range page.Users {
		if row.Username == "boundary" {
			foundBoundary = true
			if row.LastConnectedNodeID == nil || *row.LastConnectedNodeID != nodeID || row.LastConnectedNodeName != nil {
				t.Fatal("retired node history was projected incorrectly")
			}
		}
	}
	if !foundBoundary {
		t.Fatal("retired node user was omitted from the roster")
	}
	page, err = reader.List(ctx, users.Filter{Page: 1, Limit: 20, NoNode: true, Sort: "username", Order: "asc"})
	if err != nil {
		t.Fatal("no-node filter after retirement")
	}
	for _, row := range page.Users {
		if row.Username == "boundary" {
			t.Fatal("retired node user was incorrectly treated as no-node")
		}
	}
}

func seedPresenceUser(t *testing.T, ctx context.Context, db *pgxpool.Pool, name string, limit int) (uuid.UUID, string) {
	t.Helper()
	id := uuid.New()
	token := "presence-token-" + uuid.NewString()
	_, err := db.Exec(ctx, `INSERT INTO users(id,short_id,username,subscription_token,hysteria_password,
		amneziawg_private_key,amneziawg_public_key,naive_password,xray_uuid,hwid_device_limit,updated_at)
		VALUES ($1,$2,$3,$4,'synthetic','synthetic','synthetic','synthetic',$1,$5,now())`, id, id.String()[:8], name, token, limit)
	if err != nil {
		t.Fatal("seed presence user")
	}
	return id, token
}

func assertHWIDTouchOnly(t *testing.T, ctx context.Context, db *pgxpool.Pool, userID uuid.UUID, old time.Time) {
	t.Helper()
	var lastSeen time.Time
	var onlineAt *time.Time
	if err := db.QueryRow(ctx, `SELECT d.last_seen_at,t.online_at
		FROM hwid_user_devices d LEFT JOIN user_traffic t ON t.user_id=d.user_id
		WHERE d.user_id=$1 AND d.hwid='synthetic-presence-device'`, userID).Scan(&lastSeen, &onlineAt); err != nil {
		t.Fatal("read HWID-only effect")
	}
	if !lastSeen.After(old) || onlineAt != nil {
		t.Fatal("HWID request changed the wrong presence field")
	}
}

func applyPresenceSample(t *testing.T, ctx context.Context, db *pgxpool.Pool, writer *statspoll.Writer, nodeID uuid.UUID, sample statspoll.Sample, previous *statspoll.State) *statspoll.State {
	t.Helper()
	claim, err := writer.Claim(ctx, nodeID, &sample.At)
	if err != nil || claim == nil {
		t.Fatalf("claim presence sample: %v", err)
	}
	tx, err := db.Begin(ctx)
	if err != nil {
		t.Fatal("begin presence sample")
	}
	next, err := writer.Apply(ctx, tx, *claim, sample, previous)
	if err != nil {
		_ = tx.Rollback(ctx)
		t.Fatalf("apply presence sample: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal("commit presence sample")
	}
	return next
}

type presenceLifecycleDeps struct{}

func (presenceLifecycleDeps) LiveNodes(context.Context) ([]fleet.LiveNode, error) { return nil, nil }
func (presenceLifecycleDeps) Lingering(context.Context, []uuid.UUID) (map[uuid.UUID]fleet.Lingering, error) {
	return map[uuid.UUID]fleet.Lingering{}, nil
}
func (presenceLifecycleDeps) Days(context.Context, uuid.UUID, string, string) ([]metering.UsageDay, error) {
	return nil, nil
}
