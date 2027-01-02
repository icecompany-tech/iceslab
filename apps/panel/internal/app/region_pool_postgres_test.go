package app

import (
	"context"
	"errors"
	"log/slog"
	"net/url"
	"os"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/render"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/snapshot"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/contract/addressinventory"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/schema"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/settings"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/exitrights"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/topology/cascades"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/topology/cascades/input"
	wire "github.com/icecompany-tech/iceslab/packages/contract"
)

// Pause only the race case between the plan check and a real River insert.
type regionPoolEffects struct {
	hostDependencies
	during func() error
}

func (e regionPoolEffects) EnqueueInboundSync(ctx context.Context, tx pgx.Tx, node uuid.UUID) error {
	if err := e.during(); err != nil {
		return err
	}
	return e.hostDependencies.EnqueueInboundSync(ctx, tx, node)
}

func TestRegionPoolPostgres(t *testing.T) {
	const database = "iceslab_region_pool_test"
	dsn := os.Getenv("ICESLAB_REGION_POOL_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("requires a fresh loopback PostgreSQL 16 regional pool database")
	}
	u, err := url.Parse(dsn)
	if err != nil || u.Scheme != "postgres" || u.Hostname() != "127.0.0.1" || u.Path != "/"+database || u.RawPath != "" || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		t.Fatal("invalid fixture URL")
	}
	port, err := strconv.ParseUint(u.Port(), 10, 16)
	if err != nil || port == 0 {
		t.Fatal("invalid fixture port")
	}
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil || cfg.ConnConfig.Host != "127.0.0.1" || cfg.ConnConfig.Port != uint16(port) || cfg.ConnConfig.Database != database {
		t.Fatal("invalid fixture DSN")
	}
	for _, alt := range cfg.ConnConfig.Fallbacks {
		if alt.Host != "127.0.0.1" || alt.Port != uint16(port) {
			t.Fatal("invalid fixture fallback")
		}
	}
	cfg.MaxConns = 1
	ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
	defer cancel()
	db, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal("open test db")
	}
	defer db.Close()
	var fresh bool
	if err = db.QueryRow(ctx, `SELECT current_database()=$1 AND inet_server_addr()='127.0.0.1'::inet
 AND inet_server_port()=$2 AND current_setting('server_version_num')::int BETWEEN 160000 AND 169999
 AND to_regnamespace('panel') IS NULL AND to_regnamespace('panel_scheduler') IS NULL
 AND NOT EXISTS(SELECT FROM pg_class WHERE relnamespace='public'::regnamespace)`, database, int(port)).Scan(&fresh); err != nil || !fresh {
		t.Fatal("expected fresh local region database")
	}
	if err = schema.BootstrapStand(ctx, dsn, os.DirFS("../../db/migrations"), nil); err != nil {
		t.Fatal("bootstrap region database")
	}
	exec := func(stmt string, args ...any) {
		t.Helper()
		if _, err := db.Exec(ctx, stmt, args...); err != nil {
			t.Fatal(err)
		}
	}
	entry, a, b, region, other := uuid.New(), uuid.New(), uuid.New(), uuid.New(), uuid.New()
	private, vps := uuid.New(), uuid.New()
	nodes := []uuid.UUID{entry, a, b, private, vps}
	name := "regional-" + region.String()
	actor := uuid.New()
	defer func() {
		clean, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		for _, q := range []struct {
			s string
			a any
		}{
			{"DELETE FROM panel.shared_exit_region_claims WHERE region_id=$1", region},
			{"DELETE FROM panel.exit_leases WHERE operation_key=$1", name},
			{"DELETE FROM panel.exit_leases WHERE operation_key=$1", name + "-vps"},
			{"DELETE FROM panel.inbound_retirements WHERE node_id=$1", vps},
			{"DELETE FROM admin_audit_events WHERE target_kind='cascade' AND target_label=$1", name},
			{"DELETE FROM admin_users WHERE id=$1", actor},
			{"DELETE FROM cascades WHERE name=$1", name}, {"DELETE FROM panel.shared_exit_pools WHERE pool_id=$1", name},
			{"DELETE FROM panel.river_job WHERE kind='apply_node_inbounds' AND (args->>'nodeId')::uuid=ANY($1::uuid[])", nodes},
			{"DELETE FROM nodes WHERE id=ANY($1::uuid[])", nodes}, {"DELETE FROM regions WHERE id=ANY($1::uuid[])", []uuid.UUID{region, other}},
		} {
			if _, err := db.Exec(clean, q.s, q.a); err != nil {
				t.Error(err)
			}
		}
	}()
	writers, err := newUserManagementWriter(db, settings.Notifications{}, slog.Default())
	if err != nil {
		t.Fatal(err)
	}
	effects := hostDependencies{writers: writers}
	for _, r := range []uuid.UUID{region, other} {
		exec("INSERT INTO regions(id,name,code,updated_at) VALUES ($1,$2,$3,now())", r, r.String(), r.String()[:12])
	}
	for _, n := range nodes {
		exec("INSERT INTO nodes(id,name,address,heartbeat_secret,updated_at,status,region_id,country_code) VALUES($1,$2,$3,'fixture',now(),'online',$4,'NL')", n, n.String(), n.String()+".test", region)
	}
	observe := func(n uuid.UUID, ip string, secondary ...string) {
		t.Helper()
		inv := addressinventory.New(db)
		ticket, e := inv.Begin(ctx, n)
		if e != nil || ticket <= 0 {
			t.Fatal("inventory ticket")
		}
		now := time.Now().UTC()
		local := "10.61.0.10"
		addr := wire.AddressObservation{ID: exitrights.StableAddressID(n, "eth0", local).String(), Interface: "eth0", LocalIP: local, PrefixLength: 24, Up: true, Kind: "host", Observations: []wire.AddressProbe{{Observer: "obs-a", PublicIP: ip, Status: "ok"}, {Observer: "obs-b", PublicIP: ip, Status: "ok"}}}
		addresses := []wire.AddressObservation{addr}
		if len(secondary) == 1 {
			extra := addr
			extra.Interface = "eth1"
			extra.LocalIP = "10.61.1.10"
			extra.ID = exitrights.StableAddressID(n, extra.Interface, extra.LocalIP).String()
			extra.Observations = []wire.AddressProbe{{Observer: "obs-a", PublicIP: secondary[0], Status: "ok"}, {Observer: "obs-b", PublicIP: secondary[0], Status: "ok"}}
			addresses = append(addresses, extra)
		}
		ok, e := inv.Save(ctx, n, ticket, wire.AddressSnapshot{Schema: 1, NodeID: n.String(), Generation: uuid.NewString(), Revision: "1", ObservedAt: now.Format(time.RFC3339Nano), Addresses: addresses, Routes: []wire.AddressRoute{}}, now)
		if e != nil || !ok {
			t.Fatal("save regional address")
		}
	}
	observe(a, "208.67.212.81")
	observe(b, "208.67.212.82")
	observe(private, "208.67.212.83")
	candidate := exitrights.StableAddressID(private, "eth0", "10.61.0.10").String()
	owner := uuid.NewString()
	booked, err := exitrights.NewStore(db).Reserve(ctx, exitrights.LeaseRequest{
		OperationKey: name,
		Request:      exitrights.Request{UserID: owner, Product: name, PoolID: name, Protocol: "vless", ACL: exitrights.ACL{PersonalProducts: map[string]bool{name: true}, PersonalIDs: map[string]bool{candidate: true}}},
		Candidate:    exitrights.Candidate{ID: candidate, NodeID: private.String(), PoolID: name, PublicIP: "208.67.212.83", Scope: exitrights.ScopePersonal, OwnerID: owner, Weight: 1, Capacity: 1, Healthy: true, Confirmed: true, State: exitrights.AddressConfirmed},
		TTL:          time.Hour, Quarantine: time.Minute, Now: time.Now().UTC(),
	})
	if err != nil {
		t.Fatal("reserve private neighbor", err)
	}
	verifyPrivate := func() {
		t.Helper()
		var same bool
		if err := db.QueryRow(ctx, "SELECT EXISTS(SELECT 1 FROM panel.exit_leases WHERE operation_key=$1 AND node_id=$2 AND owner_id=$3 AND public_ip='208.67.212.83' AND state='reserved' AND id=$4 AND version=$5)", name, private.String(), owner, booked.ID, int64(booked.Version)).Scan(&same); err != nil || !same {
			t.Fatal("private lease changed")
		}
	}
	w := newCascadeWriter(db, effects)
	protocol, cell, underlay, cc := "xray", "vless", "awg", "NL"
	id, err := w.Create(ctx, input.Create{Name: name, Mode: "chain", Enabled: true,
		Positions:  []input.Position{{NodeIDs: []uuid.UUID{entry}, EntryProtocol: &protocol, LinkProtocol: &cell, LinkParams: &input.LinkParams{Underlay: &underlay}}},
		Directions: []input.Direction{{CountryCode: &cc, NodeIDs: []uuid.UUID{a}}}})
	if err != nil {
		t.Fatal(err)
	}
	var dir uuid.UUID
	if err = db.QueryRow(ctx, "SELECT id FROM cascade_directions WHERE cascade_id=$1 AND tag=1", id).Scan(&dir); err != nil {
		t.Fatal(err)
	}
	verify := func(jobs int, want ...uuid.UUID) {
		verifyPrivate()
		t.Helper()
		var ok bool
		err := db.QueryRow(ctx,
			// One pending job for each revision of each affected node. This stand has no worker.
			`WITH jobs AS (SELECT (args->>'nodeId')::uuid AS node_id,(args->>'requestedRevision')::bigint AS rev
 FROM panel.river_job WHERE kind='apply_node_inbounds'),
 expected AS (SELECT id AS node_id,generate_series(1,desired_revision) AS rev FROM nodes WHERE id=ANY($6::uuid[]))
 SELECT (SELECT count(*) FROM jobs)=$1 AND NOT EXISTS(TABLE expected EXCEPT ALL TABLE jobs)
 AND NOT EXISTS(TABLE jobs EXCEPT ALL TABLE expected) AND `+
				"(SELECT count(*) FROM cascade_directions WHERE cascade_id=$2)=1 AND "+
				"EXISTS(SELECT 1 FROM cascade_directions WHERE cascade_id=$2 AND id=$3 AND tag=1 AND country_code='NL') AND "+
				"(SELECT next_direction_tag FROM cascades WHERE id=$2)=2 AND "+
				"ARRAY(SELECT node_id FROM cascade_direction_nodes WHERE direction_id=$3 ORDER BY node_id)=ARRAY(SELECT unnest($4::uuid[]) ORDER BY 1) AND "+
				"ARRAY(SELECT to_node_id FROM cascade_links WHERE cascade_id=$2 AND direction_tag=1 ORDER BY to_node_id)=ARRAY(SELECT unnest($4::uuid[]) ORDER BY 1) AND "+
				"ARRAY(SELECT to_node_id FROM cascade_tunnels WHERE cascade_id=$2 ORDER BY to_node_id)=ARRAY(SELECT unnest($4::uuid[]) ORDER BY 1) AND "+
				"CASE WHEN cardinality($4::uuid[])=1 THEN ARRAY(SELECT node_id FROM cascade_hops WHERE cascade_id=$2 ORDER BY position)=ARRAY[$5::uuid,($4::uuid[])[1]] ELSE NOT EXISTS(SELECT 1 FROM cascade_hops WHERE cascade_id=$2) END",
			jobs, id, dir, want, entry, []uuid.UUID{entry, a, b}).Scan(&ok)
		if err != nil || !ok {
			t.Fatalf("stored regional graph or job mismatch for %d jobs: %v", jobs, err)
		}
	}
	verify(2, a)
	add := cascades.RegionPoolChange{CascadeID: id, DirectionID: dir, RegionID: region, NodeID: b}
	remove := add
	remove.Remove = true
	remove.NodeID = a
	preview := func(c cascades.RegionPoolChange) cascades.RegionPoolPlan {
		t.Helper()
		p, e := w.PreviewRegionPool(ctx, c)
		if e != nil || p.Digest == "" || p.Tag != 1 {
			t.Fatalf("preview: %v", e)
		}
		return p
	}
	denied := func(c cascades.RegionPoolChange, want error) {
		t.Helper()
		p, e := w.PreviewRegionPool(ctx, c)
		if !errors.Is(e, want) || p.Digest != "" {
			t.Fatalf("expected blocked plan: %v", e)
		}
	}
	denied(remove, cascades.ErrRegionNoReserve)
	protected := add
	protected.NodeID = private
	denied(protected, cascades.ErrRegionIneligible)
	p := preview(add)
	exec("INSERT INTO admin_users(id,username,password_hash,updated_at) VALUES($1,$2,'fixture',now())", actor, name)
	post := regionalHTTP(t, ctx, db, effects, actor, name)
	missing := add
	missing.CascadeID = uuid.New()
	post(missing, "", 404, 0)
	post(protected, "", 409, 0)
	post(remove, "", 409, 0)
	matchRegionalPreview(t, post(add, "", 200, 0), p)
	if w.ApplyRegionPool(ctx, protected, p.Digest) == nil {
		t.Fatal("private candidate accepted")
	}
	verify(2, a)
	if !slices.Equal(p.Before, []uuid.UUID{a}) || len(p.After) != 2 || !slices.Contains(p.After, b) || preview(add).Digest != p.Digest {
		t.Fatal("unstable pool plan")
	}
	exec("UPDATE nodes SET region_id=$1 WHERE id=$2", other, b)
	denied(add, cascades.ErrRegionIneligible)
	if w.ApplyRegionPool(ctx, add, p.Digest) == nil {
		t.Fatal("foreign region accepted")
	}
	exec("UPDATE nodes SET region_id=$1,updated_at=clock_timestamp() WHERE id=$2", region, b)
	exec("INSERT INTO panel.shared_exit_pools(pool_id) VALUES($1)", name)
	exec("INSERT INTO panel.shared_exit_candidates(pool_id,candidate_id,node_id,public_ip,group_id,weight,capacity,soft_limit,healthy,confirmed) VALUES($1,'taken',$2,'208.67.212.82','test',1,1,1,true,true)", name, other.String())
	denied(add, cascades.ErrRegionIneligible)
	exec("DELETE FROM panel.shared_exit_pools WHERE pool_id=$1", name)
	if e := w.ApplyRegionPool(ctx, add, p.Digest); !errors.Is(e, cascades.ErrRegionChanged) {
		t.Fatalf("expected stale snapshot: %v", e)
	}
	post(add, p.Digest, 409, 0)
	verify(2, a)
	p = preview(add)
	// Commit a competing sale after the plan check, before the graph commits.
	otherDB, e := pgxpool.NewWithConfig(ctx, cfg.Copy())
	if e != nil {
		t.Fatal(e)
	}
	defer otherDB.Close()
	exec("INSERT INTO panel.shared_exit_pools(pool_id) VALUES($1)", name)
	const sale = "INSERT INTO panel.shared_exit_candidates(pool_id,candidate_id,node_id,public_ip,group_id,weight,capacity,soft_limit,healthy,confirmed) VALUES($1,'race',$2,'208.67.212.82','test',1,1,1,true,true)"
	sold := false
	concurrent := newCascadeWriter(db, regionPoolEffects{hostDependencies: effects, during: func() error {
		if sold {
			return nil
		}
		bounded, cancel := context.WithTimeout(ctx, 4*time.Second)
		defer cancel()
		_, err := otherDB.Exec(bounded, sale, name, other.String())
		sold = err == nil
		return err
	}})
	err = concurrent.ApplyRegionPool(ctx, add, p.Digest)
	var pgErr *pgconn.PgError
	if !sold || !errors.As(err, &pgErr) || pgErr.Code != "40001" {
		t.Fatalf("expected sale to invalidate serializable graph: %v", err)
	}
	verify(2, a)
	exec("DELETE FROM panel.shared_exit_candidates WHERE pool_id=$1", name)
	matchRegionalPreview(t, post(add, "", 200, 0), p)
	// A deleted administrator fails the audit FK. Roll the graph and queue back together.
	regionalHTTP(t, ctx, db, effects, uuid.New(), "missing-admin")(add, p.Digest, 500, 0)
	verify(2, a)
	post(add, p.Digest, 200, 1)
	post(add, p.Digest, 409, 1)
	verify(5, a, b)
	if _, err = otherDB.Exec(ctx, sale, name, other.String()); !errors.As(err, &pgErr) || pgErr.Code != "23505" || pgErr.ConstraintName != "regional_exit_conflict" {
		t.Fatalf("active regional IP must refuse sale: %v", err)
	}
	exec("UPDATE nodes SET status='offline' WHERE id=$1", a)
	p = preview(remove)
	if !slices.Equal(p.After, []uuid.UUID{b}) {
		t.Fatal("wrong reserve")
	}
	exec("UPDATE nodes SET status='offline' WHERE id=$1", b)
	if w.ApplyRegionPool(ctx, remove, p.Digest) == nil {
		t.Fatal("offline survivor accepted")
	}
	verify(5, a, b)
	exec("UPDATE nodes SET status='online' WHERE id=$1", b)
	p = preview(remove)
	matchRegionalPreview(t, post(remove, "", 200, 1), p)
	post(remove, p.Digest, 200, 2)
	verify(8, b)
	exec("UPDATE nodes SET status='offline' WHERE id=$1", private)
	denied(protected, cascades.ErrRegionIneligible)
	verify(8, b)
	exec("UPDATE nodes SET status='online' WHERE id=$1", private)
	denied(protected, cascades.ErrRegionIneligible)
	verify(8, b)
	remove.NodeID = b
	denied(remove, cascades.ErrRegionNoReserve)
	add.NodeID = a
	denied(add, cascades.ErrRegionIneligible)
	exec("UPDATE nodes SET status='online' WHERE id=$1", a)
	observe(a, "208.67.212.81")
	if err = w.ApplyRegionPool(ctx, add, preview(add).Digest); err != nil {
		t.Fatal(err)
	}
	verify(11, a, b)

	// A late measurement is evidence, not another sale. Keep both the
	// dedicated protection and the regional withdrawal visible.
	observe(vps, "208.67.212.84")
	exec(`WITH applied AS (
 UPDATE nodes SET desired_revision=1,applied_revision=1,config_changed_at=now(),last_inbound_sync_at=now()
 WHERE id=$1 RETURNING id,applied_revision,address,last_inbound_sync_at)
 INSERT INTO panel.inbound_retirements(node_id,revision,target,built_at,generation)
 SELECT a.id,a.applied_revision,a.address,a.last_inbound_sync_at,i.generation
 FROM applied a JOIN panel.node_address_inventory i ON i.node_id=a.id`, vps)
	lease, e := exitrights.NewStore(db).ReserveDedicated(ctx, exitrights.LeaseRequest{
		OperationKey: name + "-vps", Now: time.Now().UTC(), TTL: 5 * time.Minute, Quarantine: time.Minute,
		Request:   exitrights.Request{UserID: owner, PoolID: name, Product: name, Protocol: "xray", ACL: exitrights.ACL{PersonalProducts: map[string]bool{name: true}, DedicatedNodeIDs: map[string]bool{vps.String(): true}}},
		Candidate: exitrights.Candidate{PoolID: name, NodeID: vps.String(), OwnerID: owner, Scope: exitrights.ScopeDedicated, Weight: 1, Capacity: 1},
	})
	if e != nil {
		t.Fatal("reserve synthetic VPS", e)
	}
	visibility := func(want int) {
		t.Helper()
		hosts := []snapshot.DirectHost{{ID: "control"}, {CascadeID: id.String()}, {ChainGate: id.String()}, {Extra: &render.ClientLinkOptions{EntryCascadeID: id.String()}}}
		if err := pgx.BeginTxFunc(ctx, db, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
			visible, err := filterRegionalHosts(ctx, tx, hosts)
			if err != nil {
				return err
			}
			if len(visible) != want || visible[0].ID != "control" {
				return errors.New("conflicted regional host leaked or control lost")
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	ack := func(nodes ...uuid.UUID) {
		t.Helper()
		exec("UPDATE nodes SET applied_revision=desired_revision,last_inbound_sync_at=clock_timestamp(),last_inbound_sync_error=NULL WHERE id=ANY($1::uuid[])", nodes)
	}
	ack(entry, a, b)
	visibility(4)
	observe(vps, "208.67.212.84", "208.67.212.82")
	var protectedIP bool
	if err := db.QueryRow(ctx, `SELECT EXISTS(SELECT FROM panel.shared_exit_region_claims r
 JOIN panel.exit_lease_address_claims l USING(public_ip)
 WHERE l.lease_id=$1 AND r.node_id=$2 AND r.conflicted AND r.public_ip='208.67.212.82')`, lease.ID, b).Scan(&protectedIP); err != nil || !protectedIP {
		t.Fatal("secondary address was lost or regional exclusion not latched")
	}
	visibility(1)
	observe(vps, "208.67.212.84")
	visibility(1)
	verify(11, a, b)
	// Removing the conflicted member is the only permissible change to it.
	if err = w.ApplyRegionPool(ctx, remove, preview(remove).Digest); err != nil {
		t.Fatal(err)
	}
	verify(14, a)
	visibility(1)
	ack(entry, a)
	visibility(1)
	// The ordinary editor must not be able to replace a protected direction
	// and thereby erase the link between old claims and pending revisions.
	replace := input.Update{PositionsSet: true, DirectionsSet: true, Create: input.Create{
		Positions:  []input.Position{{NodeIDs: []uuid.UUID{entry}, EntryProtocol: &protocol, LinkProtocol: &cell, LinkParams: &input.LinkParams{Underlay: &underlay}}},
		Directions: []input.Direction{{CountryCode: &cc, NodeIDs: []uuid.UUID{a}}},
	}}
	if err := w.UpdateFields(ctx, id, replace); !errors.Is(err, cascades.ErrRegionChanged) {
		t.Fatalf("ordinary redraw bypassed regional gate: %v", err)
	}
	verify(14, a)
	visibility(1)
	ack(b)
	visibility(4)
	add.NodeID = b
	denied(add, cascades.ErrRegionIneligible)
	verify(14, a)
	// An old binary without the regional callback can still write the public
	// graph. Losing its original direction must never reopen publication.
	legacy := cascades.NewWriter(db, cascades.WriterDependencies{Effects: effects})
	if err = legacy.UpdateFields(ctx, id, replace); err != nil {
		t.Fatal(err)
	}
	visibility(1)
	ack(entry, a, b)
	visibility(1)
}
