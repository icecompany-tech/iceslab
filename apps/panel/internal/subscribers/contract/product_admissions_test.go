package contract_test

import (
	"context"
	"log/slog"
	"net/url"
	"os"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	catalog "github.com/icecompany-tech/iceslab/apps/panel/internal/catalog/contract"
	fleet "github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/contract"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/schema"
	routing "github.com/icecompany-tech/iceslab/apps/panel/internal/routing/contract"
	subscribers "github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/contract"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/contract/productaccess"
	topology "github.com/icecompany-tech/iceslab/apps/panel/internal/topology/contract"
)

func productAdmissionsDB(t *testing.T) *pgxpool.Pool {
	t.Helper()
	const name = "iceslab_product_admissions_test"
	dsn := os.Getenv("ICESLAB_PRODUCT_ADMISSIONS_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("requires an empty loopback product admissions database")
	}
	u, err := url.Parse(dsn)
	if err != nil || (u.Scheme != "postgres" && u.Scheme != "postgresql") || u.Hostname() != "127.0.0.1" ||
		u.Path != "/"+name || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		t.Fatal("requires dedicated product admissions URL without options")
	}
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil || cfg.ConnConfig.Host != "127.0.0.1" || cfg.ConnConfig.Database != name {
		t.Fatal("invalid product admissions test configuration")
	}
	ctx := t.Context()
	db, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal("open product admissions test database")
	}
	t.Cleanup(db.Close)
	var fresh bool
	err = db.QueryRow(ctx, `SELECT current_database() = $1 AND inet_server_addr() = '127.0.0.1'::inet
		AND to_regclass('public.users') IS NULL AND to_regnamespace('panel') IS NULL
		AND NOT EXISTS (SELECT FROM pg_class WHERE relnamespace = 'public'::regnamespace)`, name).Scan(&fresh)
	if err != nil || !fresh {
		t.Fatal("refusing to migrate a nonempty or foreign database")
	}
	if err := schema.BootstrapStand(ctx, dsn, os.DirFS("../../../db/migrations"), slog.New(slog.DiscardHandler)); err != nil {
		t.Fatalf("bootstrap product admissions: %v", err)
	}
	return db
}

func TestProductBindingAdmissionsPostgres(t *testing.T) {
	ctx := t.Context()
	db := productAdmissionsDB(t)
	at := time.Now().UTC().Truncate(time.Millisecond)
	node, product := uuid.New(), uuid.New()
	owner, other := uuid.New(), uuid.New()
	granting, narrowed := uuid.New(), uuid.New()
	profile, managed, legacy := uuid.New(), uuid.New(), uuid.New()
	host, legacyHost := uuid.New(), uuid.New()
	tx, err := db.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := tx.Exec(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO nodes(id,name,address,status,heartbeat_secret,last_inbound_sync_at,updated_at)
		VALUES($1,'entry','192.0.2.21','online','synthetic',now(),now())`, node)
	exec("INSERT INTO groups(id,name,updated_at) VALUES($1,'grant',now()),($2,'narrow',now())", granting, narrowed)
	for name, id := range map[string]uuid.UUID{"one": owner, "two": other, "unknown": uuid.Nil} {
		exec(`INSERT INTO users(id,short_id,username,subscription_token,hysteria_password,amneziawg_private_key,
			amneziawg_public_key,naive_password,xray_uuid,updated_at)
			VALUES($1,$2,$2,$2,'hy','private',$2,'nv',$3,now())`, id, name, uuid.New())
		exec("INSERT INTO group_members(group_id,user_id) VALUES($1,$3),($2,$3)", granting, narrowed, id)
	}
	for i, b := range []struct{ profile, binding, host uuid.UUID }{
		{profile, managed, host}, {uuid.New(), legacy, legacyHost},
	} {
		exec("INSERT INTO profiles(id,name,protocol,config) VALUES($1,$2,'xray','{}')", b.profile, b.profile.String())
		exec(`INSERT INTO profile_node_bindings(id,profile_id,node_id,port,transport)
			VALUES($1,$2,$3,$4,'tcp')`, b.binding, b.profile, node, 8443+i)
		exec("INSERT INTO hosts(id,binding_id,updated_at) VALUES($1,$2,now())", b.host, b.binding)
		exec("INSERT INTO group_profiles(group_id,profile_id) VALUES($1,$3),($2,$3)", granting, narrowed, b.profile)
	}
	exec("INSERT INTO group_hosts(group_id,host_id) VALUES($1,$2)", narrowed, legacyHost)

	// Compare incremental delivery, full replacement and recovery. A user with
	// no remaining rights must get an explicit remove and never a wildcard.
	check := func(user uuid.UUID, ids ...uuid.UUID) {
		t.Helper()
		want := make([]string, len(ids))
		for i, id := range ids {
			want[i] = id.String()
		}
		slices.Sort(want)
		all, err := subscribers.DesiredMembership(ctx, tx, user, at)
		index := slices.IndexFunc(all, func(m subscribers.MembershipTarget) bool { return m.NodeID == node })
		if err != nil || index < 0 {
			t.Fatalf("membership discovery: %v", err)
		}
		one, err := subscribers.DesiredNodeMembership(ctx, tx, user, node, at)
		if err != nil || one == nil || !reflect.DeepEqual(*one, all[index]) || one.CascadeAdd != nil {
			t.Fatalf("child membership differs from discovery: %v", err)
		}
		if len(ids) == 0 {
			if one.Action != subscribers.MembershipRemove || one.Add != nil {
				t.Fatal("last binding withdrawal did not remove the user")
			}
		} else if one.Action != subscribers.MembershipAdd || one.Add == nil || one.Add.InboundIDs == nil ||
			!slices.Equal(*one.Add.InboundIDs, want) {
			t.Fatal("wrong incremental binding scope")
		}
		admissions, err := subscribers.NodeAdmissionsInTx(ctx, tx, node, at)
		if err != nil {
			t.Fatal(err)
		}
		i := slices.IndexFunc(admissions, func(a subscribers.NodeAdmission) bool { return a.UserID == user })
		if i < 0 || admissions[i].InboundIDs == nil || len(admissions[i].InboundIDs) != len(want) {
			t.Fatal("wrong recovery scope")
		}
		for j, id := range admissions[i].InboundIDs {
			if id.String() != want[j] {
				t.Fatal("wrong recovery binding")
			}
		}
		roster, err := subscribers.InboundRoster(ctx, tx, node, at)
		if err != nil || i >= len(roster) || roster[i].Request.UserID != user.String() ||
			roster[i].Request.InboundIDs == nil || !slices.Equal(*roster[i].Request.InboundIDs, want) {
			t.Fatalf("wrong full replacement scope: %v", err)
		}
	}

	check(owner, managed, legacy)
	if err := productaccess.Lock(ctx, tx); err != nil {
		t.Fatal(err)
	}
	bindings, err := productaccess.ResolveBindings(ctx, tx, []uuid.UUID{managed})
	if err != nil || len(bindings) != 1 {
		t.Fatalf("resolve direct binding: %v", err)
	}
	bindings[0].ProductID = product
	replace := func(version int64, rows []productaccess.Binding) {
		t.Helper()
		if v, err := productaccess.WriteProduct(ctx, tx, product, version, rows); err != nil || v != version+1 {
			t.Fatalf("replace product bindings: %v", err)
		}
	}
	replace(0, bindings)
	check(owner, legacy)
	assign := func(a *productaccess.Assignment) {
		t.Helper()
		v, err := productaccess.WriteAssignment(ctx, tx, *a, a.Version)
		if err != nil || v != a.Version+1 {
			t.Fatalf("write assignment with version %d: %v", a.Version, err)
		}
		a.Version = v
	}
	// A grant in a second squad without this host cannot complete the first.
	narrowGrant := productaccess.Assignment{ID: uuid.New(), ProductID: product, SquadID: narrowed}
	assign(&narrowGrant)
	check(owner, legacy)
	personal := productaccess.Assignment{ID: uuid.New(), ProductID: product, UserID: owner}
	assign(&personal)
	check(owner, managed, legacy)
	check(other, legacy)
	// Even a squad that cannot supply this particular host can still deny it.
	narrowGrant.Denied = true
	assign(&narrowGrant)
	check(owner, legacy)
	narrowGrant.Denied = false
	assign(&narrowGrant)
	// The product cutoff is exact even though subscriber status uses milliseconds.
	at = at.Add(500 * time.Microsecond)
	personal.ExpiresAt = at
	assign(&personal)
	check(owner, legacy)
	personal.ExpiresAt, personal.Revoked = at.Add(time.Hour), true
	assign(&personal)
	check(owner, legacy)
	exec("INSERT INTO group_hosts(group_id,host_id) VALUES($1,$2)", narrowed, host)
	check(other, managed, legacy)
	check(uuid.Nil, legacy)
	// An unproven private lease must not fall back to the squad's shared grant.
	private := productaccess.Assignment{
		ID: uuid.New(), ProductID: product, UserID: owner,
		LeaseID: uuid.New(), LeaseVersion: 1, ExpiresAt: at.Add(time.Hour),
	}
	assign(&private)
	check(owner, legacy)
	private.ExpiresAt = at
	assign(&private)
	check(owner, legacy)
	check(other, managed, legacy)
	exec("UPDATE panel.product_access_bindings SET node_id=$1", uuid.New())
	check(other, legacy)
	exec("UPDATE panel.product_access_bindings SET node_id=$1", node)
	exec("DELETE FROM group_profiles WHERE profile_id=$1", profile)
	check(other, legacy)
	exec("INSERT INTO group_profiles(group_id,profile_id) VALUES($1,$2)", narrowed, profile)
	exec("UPDATE profile_node_bindings SET enabled=false WHERE id=$1", legacy)
	check(other, managed)
	narrowGrant.Revoked = true
	assign(&narrowGrant)
	assign(&productaccess.Assignment{ID: uuid.New(), ProductID: product, UserID: other})
	check(other, managed)
	check(owner)
	exec("UPDATE profiles SET engine='singbox' WHERE id=$1", profile)
	check(other)
	exec("UPDATE profiles SET engine='xray' WHERE id=$1", profile)
	check(other, managed)

	// Changing the entry type cannot convert a direct product into cascade access.
	cascade, position, direction, exit := uuid.New(), uuid.New(), uuid.New(), uuid.New()
	exec("INSERT INTO nodes(id,name,address,status,heartbeat_secret,updated_at) VALUES($1,'exit','192.0.2.22','online','fixture',now())", exit)
	exec("INSERT INTO cascades(id,name,enabled,updated_at) VALUES($1,'test',true,now())", cascade)
	exec("INSERT INTO cascade_positions(id,cascade_id,position,entry_protocol) VALUES($1,$2,0,'xray')", position, cascade)
	exec("INSERT INTO cascade_position_nodes(position_id,node_id) VALUES($1,$2)", position, node)
	exec("INSERT INTO cascade_directions(id,cascade_id,tag,country_code) VALUES($1,$2,1,'NL')", direction, cascade)
	exec("INSERT INTO cascade_direction_nodes(direction_id,node_id) VALUES($1,$2)", direction, exit)
	gates := subscribers.NewGates(tx, subscribers.GateSources{
		Topology: topology.NewReader(tx), Bindings: catalog.NewPushed(tx), Policies: routing.RoutePolicies(tx), Nodes: fleet.NewNodes(tx),
	})
	gate, err := gates.At(at).EntryGate(ctx, node, cascade)
	if err != nil || gate.Kind != subscribers.GateByPeople || len(gate.AllowedTagsOf) != 0 {
		t.Fatalf("direct product leaked into entry tags: %v", err)
	}
	check(other)
	check(owner)
	exec("UPDATE profile_node_bindings SET enabled=true WHERE id=$1", legacy)
	gate, err = gates.At(at).EntryGate(ctx, node, cascade)
	if err != nil || len(gate.AllowedTagsOf[other.String()]) == 0 || len(gate.AllowedTagsOf[owner.String()]) == 0 {
		t.Fatalf("lost independent legacy entry tags: %v", err)
	}
	for _, id := range []uuid.UUID{owner, other} {
		target, err := subscribers.DesiredNodeMembership(ctx, tx, id, node, at)
		if err != nil || target == nil || target.Add != nil || target.CascadeAdd == nil || target.CascadeAdd.InboundIDs == nil ||
			!slices.Equal(*target.CascadeAdd.InboundIDs, []string{legacy.String()}) {
			t.Fatalf("wrong prepared cascade scope: %v", err)
		}
	}

	// The temporary cascade changed eligibility only. A retired product
	// binding, on the other hand, cannot become an unmanaged grant again.
	exec("UPDATE cascades SET enabled=false WHERE id=$1", cascade)
	check(other, managed, legacy)
	replace(1, nil)
	check(other, legacy)

	// A partially missing product schema is an error, never legacy access.
	exec("ALTER TABLE panel.product_access_assignments RENAME TO unavailable_assignments")
	if target, err := subscribers.DesiredNodeMembership(ctx, tx, other, node, at); err == nil || target != nil {
		t.Fatal("failed SQL read returned a membership")
	}
}
