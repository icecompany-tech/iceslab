package parity_test

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	provision "github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/contract"
	routing "github.com/icecompany-tech/iceslab/apps/panel/internal/routing/contract"
	subscribers "github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/contract"
	wire "github.com/icecompany-tech/iceslab/packages/contract"
	"github.com/jackc/pgx/v5"
)

type noAdsSync struct {
	job, requested, prior int64
	sync                  time.Time
}

// The DNS editor is the only producer of this full push. Require the exact
// committed job even when several unrelated product edits predate the worker.
func enqueueNoAdsDNS(t *testing.T, f productAccessOperator, x productAccessFixture, dns json.RawMessage) noAdsSync {
	t.Helper()
	var s noAdsSync
	var mark int64
	if f.pool.QueryRow(f.ctx, `SELECT COALESCE((SELECT max(id) FROM panel.river_job),0),applied_revision,last_inbound_sync_at
 FROM nodes WHERE id=$1 AND desired_revision=applied_revision AND last_inbound_sync_error IS NULL`, x.node).Scan(&mark, &s.prior, &s.sync) != nil {
		t.Fatal("missing clean sync baseline")
	}
	if code, _ := f.request(t, true, http.MethodPut, "/api/nodes/"+x.node.String()+"/dns", map[string]any{"dns": dns}, f.origin); code != 200 {
		t.Fatalf("operator DNS HTTP %d", code)
	}
	rows, err := f.pool.Query(f.ctx, `SELECT j.id,n.desired_revision FROM panel.river_job j JOIN nodes n ON j.args->>'nodeId'=n.id::text
 WHERE n.id=$1 AND j.id>$2 AND j.kind='apply_node_inbounds' AND j.queue='inbound_sync' AND (j.args->>'requestedRevision')::bigint=n.desired_revision
 AND n.desired_revision>$3 AND n.applied_revision=$3 AND n.last_inbound_sync_at=$4 AND n.dns=$5::jsonb`, x.node, mark, s.prior, s.sync, dns)
	if err != nil {
		t.Fatal("queue sync lookup")
	}
	defer rows.Close()
	if !rows.Next() || rows.Scan(&s.job, &s.requested) != nil || rows.Next() || rows.Err() != nil {
		t.Fatal("expected one new pending inbound job")
	}
	return s
}

// The agent holds /addUsers before invoking the production handler.
// A successful /applyInboundsProfiled by itself must not advance the node.
func (s noAdsSync) checkInitial(t *testing.T, f productAccessOperator, x productAccessFixture, dir string, wait func(string, string, ...any)) {
	t.Helper()
	// A clean migration installs a route policy referencing two GeoSite
	// categories, but supplies no blobs. The first attempt must stop here.
	wait("missing geo", `SELECT current_database()='iceslab_product_access_test' AND NOT EXISTS(SELECT FROM geo_sets)
 AND j.attempt=1 AND j.state IN ('retryable','available') AND n.last_inbound_sync_error->>'code'='geo-preparation'
 AND n.applied_revision=$3 AND n.last_inbound_sync_at=$4 FROM nodes n, panel.river_job j WHERE n.id=$1 AND j.id=$2`, x.node, s.job, s.prior, s.sync)
	if _, e := os.Lstat(filepath.Join(dir, "push.sha")); !os.IsNotExist(e) {
		t.Fatal("pushed without GeoSite")
	}
	_, _, cleanup := seedVerifiedGeoRows(t, f.pool)
	f.cleanup(cleanup)
	for end := time.Now().Add(22 * time.Second); ; {
		if info, e := os.Lstat(filepath.Join(dir, "roster.waiting")); e == nil && info.Mode() == 0600 {
			break
		}
		var state, reason string
		var attempt int
		if f.pool.QueryRow(f.ctx, `SELECT j.state::text,j.attempt,coalesce(n.last_inbound_sync_error->>'code','none') FROM panel.river_job j, nodes n WHERE j.id=$1 AND n.id=$2`, s.job, x.node).Scan(&state, &attempt, &reason) != nil {
			t.Fatal("inbound status unavailable")
		}
		if reason != "geo-preparation" || state == "completed" || attempt > 2 || time.Now().After(end) {
			_, err := os.Lstat(filepath.Join(dir, "push.sha"))
			t.Fatalf("inbound before roster state %s attempt %d push %t reason %s", state, attempt, err == nil, reason)
		}
		time.Sleep(30 * time.Millisecond)
	}
	requirePending := func() {
		t.Helper()
		var pending bool
		if err := f.pool.QueryRow(f.ctx, `SELECT j.state='running' AND j.attempt=2 AND n.desired_revision=$3 AND n.applied_revision=$4 AND n.last_inbound_sync_at=$5 AND n.last_inbound_sync_error->>'code'='geo-preparation'
 FROM nodes n JOIN panel.river_job j ON j.args->>'nodeId'=n.id::text WHERE n.id=$1 AND j.id=$2`, x.node, s.job, s.requested, s.prior, s.sync).Scan(&pending); err != nil || !pending {
			t.Fatal("full push acknowledged before roster")
		}
	}
	requirePending()
	matches := func(file string, body any) bool {
		raw, err := json.Marshal(body)
		data, e := os.ReadFile(filepath.Join(dir, file))
		return e == nil && err == nil && string(data) == fmt.Sprintf("%x", sha256.Sum256(raw))
	}
	err := pgx.BeginTxFunc(f.ctx, f.pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		at := time.Now()
		req, e := provision.InboundRequest(f.ctx, tx, x.node, at)
		if e != nil || req == nil {
			return fmt.Errorf("inbound render")
		}
		sets := routing.NewGeoSets(nil).WithDB(tx)
		all, e := sets.ByNames(f.ctx, []string{"geosite"})
		if e != nil || len(all) != 1 || all[0].Current == nil {
			return fmt.Errorf("missing test GeoSite")
		}
		current := all[0].Current
		ver := routing.VersionRef{Version: current.Version, Sha256: current.Sha256, SizeBytes: current.SizeBytes}
		files, e := sets.FilesOf(f.ctx, all[0], ver, []string{"category-ads-all", "google"})
		if e != nil || len(files) != 3 || files[0].Sha256 != fmt.Sprintf("%x", sha256.Sum256(minimalGeoSiteDat())) {
			return fmt.Errorf("wrong GeoSite files")
		}
		req.Geo = &wire.NodeGeo{Version: routing.GeoVersionOf(files)}
		for _, file := range files {
			req.Geo.Files = append(req.Geo.Files, wire.NodeGeoFile{Name: file.Name, Sha256: file.Sha256, Size: int64(file.Size), Reader: file.Reader})
		}
		if req.Chain == nil || req.Chain.UserCore == nil || len(req.Policy) == 0 || len(req.Dns) == 0 || len(req.Inbounds) != 1 || req.Inbounds[0].ID != x.bindingA.String() || req.Inbounds[0].Port != 12443 || !matches("push.sha", req) {
			return fmt.Errorf("profile payload mismatch")
		}
		var initial struct {
			RoutingRules []struct {
				VlessRoute, OutboundTag string
				User                    json.RawMessage
			}
		}
		if json.Unmarshal(req.Chain.UserCore.Fragments, &initial) != nil {
			return fmt.Errorf("missing base rules")
		}
		open := 0
		for _, rule := range initial.RoutingRules {
			if strings.Contains(","+rule.VlessRoute+",", ",1,") {
				if rule.User != nil || rule.OutboundTag != "cascade-link-out-chain-d1" {
					return fmt.Errorf("initial p0 already scoped")
				}
				open++
			}
		}
		if open != 1 {
			return fmt.Errorf("expected one open p0")
		}
		roster, e := subscribers.InboundRoster(f.ctx, tx, x.node, at)
		if e != nil || len(roster) != 2 {
			return fmt.Errorf("roster size")
		}
		seen := map[string]bool{x.userA.String(): true, x.userB.String(): true}
		var want wire.AddUsersRequest
		for _, row := range roster {
			u := row.Request
			if !seen[u.UserID] || u.InboundIDs == nil || len(*u.InboundIDs) != 1 || (*u.InboundIDs)[0] != x.bindingA.String() {
				return fmt.Errorf("roster scope")
			}
			delete(seen, u.UserID)
			want.Users = append(want.Users, u)
		}
		if !matches("roster.sha", want) {
			return fmt.Errorf("roster payload mismatch")
		}
		return nil
	})
	if err != nil {
		t.Fatalf("initial delivery: %v", err)
	}
	waitE4BridgeMarker(t, filepath.Join(dir, "roster.denied"))
	requirePending()
	writeE4BridgeMarker(t, filepath.Join(dir, "roster.release"))
	wait("full push", `SELECT j.state='completed' AND j.attempt=2 AND j.metadata#>>'{output,state}'='acknowledged'
 AND (j.metadata#>>'{output,revision}')::bigint=$3 AND n.desired_revision=$3 AND n.applied_revision=$3
 AND n.last_inbound_sync_at>$4 AND n.last_inbound_sync_at>=n.config_changed_at AND n.last_inbound_sync_error IS NULL
 FROM nodes n JOIN panel.river_job j ON j.args->>'nodeId'=n.id::text WHERE n.id=$1 AND j.id=$2`, x.node, s.job, s.requested, s.sync)
}

func checkNoAdsRestores(t *testing.T, f productAccessOperator, x productAccessFixture, base *wire.EntryDrawing, observed string, after int64) int64 {
	t.Helper()
	digest, err := wire.EntryDrawingDigest(*base)
	if err != nil {
		t.Fatal("base digest")
	}
	var prior int64
	var expected string
	path := "/reconcileEntryUserProfiled"
	if after > 0 {
		// Recovery after the forced withdrawal must restore the restricted
		// profile under a live watch for both roster members.
		path = "/reconcileEntryUserWatchedProfiled"
	}
	for _, user := range []string{x.userA.String(), x.userB.String()} {
		var revision int64
		var epoch string
		err = f.pool.QueryRow(f.ctx, `SELECT (j.metadata#>>'{output,revision}')::bigint,e.epoch FROM panel.river_job j JOIN panel.entry_roster_epochs e ON e.node_id=$1
WHERE j.kind='membership_entry_restore' AND j.args->>'nodeId'=e.node_id::text AND j.args->>'userId'=$2 AND j.args->>'epoch'=e.epoch
AND j.metadata#>>'{output,drawingDigest}'=$3`, x.node, user, digest).Scan(&revision, &epoch)
		if err != nil || revision <= after || revision == prior || len(epoch) != 64 {
			t.Fatal("invalid roster restore receipt")
		}
		line := fmt.Sprintf("%s %d false %s %s %s\n", user, revision, path, digest, epoch)
		if revision > prior {
			expected += line
			prior = revision
		} else {
			expected = line + expected
		}
	}
	if after > 0 && observed != expected || after == 0 && (!strings.HasSuffix(observed, expected) || strings.Count(observed, "\n") < 4) {
		t.Fatalf("unexpected restore commands total %d expected pair %t", strings.Count(observed, "\n"), strings.Contains(observed, expected))
	}
	return prior
}

func holdNoAdsFanout(t *testing.T, f productAccessOperator) func() {
	t.Helper()
	// Lock only older subscriber fanout rows during the first full push. The
	// worker can fetch the inbound job but cannot race a versioned user add.
	tx, err := f.pool.Begin(f.ctx)
	if err != nil {
		t.Fatal("hold old fanout")
	}
	tag, err := tx.Exec(f.ctx, `SELECT id FROM panel.river_job WHERE queue='memberships' AND state='available' FOR UPDATE`)
	if err != nil || tag.RowsAffected() == 0 {
		_ = tx.Rollback(f.ctx)
		t.Fatal("missing prior membership jobs")
	}
	return func() {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		if err := tx.Rollback(ctx); err != nil && err != pgx.ErrTxClosed {
			t.Error("release old fanout")
		}
	}
}
