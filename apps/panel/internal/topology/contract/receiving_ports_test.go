package contract

import (
	"os"
	"slices"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
)

// The operator sees the first matching cascade. Fastify appends link owners,
// then tunnel owners, then owners found only in legacy hop configurations.
func TestReceivingPortCascades(t *testing.T) {
	dsn := os.Getenv("PANEL_TEST_DATABASE_URL")
	if dsn == "" {
		if os.Getenv("CI") != "" {
			t.Fatal("PANEL_TEST_DATABASE_URL is required in CI")
		}
		t.Skip("PANEL_TEST_DATABASE_URL is not set")
	}
	ctx := t.Context()
	db, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	tx, err := db.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := tx.Rollback(ctx); err != nil {
			t.Errorf("rollback fixture: %v", err)
		}
	}()
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := tx.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	entry, receiver, other := uuid.New(), uuid.New(), uuid.New()
	for _, id := range []uuid.UUID{entry, receiver, other} {
		exec("INSERT INTO nodes(id,name,address,heartbeat_secret,updated_at) VALUES($1,$2,$3,'fixture',now())", id, id.String(), id.String()+".test")
	}
	type owner struct {
		id   uuid.UUID
		name string
	}
	makeOwner := func(label string) owner {
		t.Helper()
		id := uuid.New()
		name := label + "-" + id.String()
		exec("INSERT INTO cascades(id,name,updated_at) VALUES($1,$2,now())", id, name)
		return owner{id, name}
	}
	hop := func(c owner, node uuid.UUID, pos int, config string) {
		t.Helper()
		exec("INSERT INTO cascade_hops(id,cascade_id,node_id,position,link_config) VALUES($1,$2,$3,$4,$5)", uuid.New(), c.id, node, pos, config)
	}
	link := func(c owner, target uuid.UUID, tag, port int, config string) {
		t.Helper()
		// The cell comes from the config, even when the convenience column disagrees.
		exec("INSERT INTO cascade_links(id,cascade_id,from_node_id,to_node_id,direction_tag,protocol,config,port) VALUES($1,$2,$3,$4,$5,'vless',$6,$7)", uuid.New(), c.id, entry, target, tag, config, port)
	}
	tunnel := func(c owner, target uuid.UUID, port int) {
		t.Helper()
		exec(`INSERT INTO cascade_tunnels(id,cascade_id,from_node_id,to_node_id,"index",port,config)
			VALUES($1,$2,$3,$4,(SELECT coalesce(max("index"),0)+1 FROM cascade_tunnels),$5,'{}')`, uuid.New(), c.id, entry, target, port)
	}
	reader := NewReader(tx)
	check := func(node uuid.UUID, port int32, proto string, owners ...owner) {
		t.Helper()
		got, err := reader.ReceivingPortCascades(ctx, node, port, proto)
		if err != nil {
			t.Fatal(err)
		}
		want := make([]string, len(owners))
		for i, o := range owners {
			want[i] = o.name
		}
		if !slices.Equal(got, want) {
			t.Errorf("%s %d/%s: got %v, want %v", node, port, proto, got, want)
		}
	}
	checkExposure := func(node uuid.UUID, port int32, proto string, owners ...owner) {
		t.Helper()
		got, err := reader.ExposurePortCascades(ctx, node, port, proto)
		if err != nil {
			t.Fatal(err)
		}
		want := make([]string, len(owners))
		for i, o := range owners {
			want[i] = o.name
		}
		if !slices.Equal(got, want) {
			t.Errorf("exposure %s %d/%s: got %v, want %v", node, port, proto, got, want)
		}
	}

	fresh, awg, chain := makeOwner("z-fresh"), makeOwner("m-awg"), makeOwner("a-chain")
	disabled := makeOwner("disabled")
	exec("UPDATE cascades SET enabled=false WHERE id=$1", disabled.id)
	link(disabled, receiver, 9, 24122, `{"protocol":"vless"}`)
	checkExposure(receiver, 24122, "tcp")
	link(fresh, receiver, 1, 24123, `{"protocol":"shadowsocks"}`)
	link(fresh, receiver, 2, 24123, `{"protocol":"shadowsocks"}`)
	tunnel(fresh, receiver, 24123)
	hop(fresh, entry, 0, `{"protocol":"shadowsocks","port":24123}`)
	hop(fresh, receiver, 5, `null`)
	tunnel(awg, receiver, 24123)
	hop(chain, entry, 2, `{"protocol":"tuic","port":24123}`)
	hop(chain, receiver, 8, `null`)
	checkExposure(receiver, 24123, "udp", fresh, awg, chain)
	checkExposure(receiver, 24123, "tcp", fresh)
	check(receiver, 24123, "udp", fresh, awg, chain)
	check(receiver, 24123, "tcp", fresh)
	check(entry, 24123, "udp")
	check(other, 24123, "udp")

	exit := makeOwner("exit")
	hop(exit, entry, 0, `null`)
	hop(exit, receiver, 1, `{"protocol":"hy2","port":24000}`)
	checkExposure(receiver, 24000, "udp", exit)
	check(receiver, 24000, "udp", exit)
	check(receiver, 24000, "tcp")
	check(entry, 24000, "udp")

	older := makeOwner("legacy")
	hop(older, entry, 0, `{"port":23999}`)
	hop(older, receiver, 1, `{"protocol":"tuic","port":"24002"}`)
	check(receiver, 23999, "tcp")
	check(receiver, 24002, "udp")

	link(fresh, other, 3, 23999, `{"protocol":"vless"}`)
	check(other, 23999, "tcp", fresh)
	check(other, 23999, "udp")
	link(fresh, other, 4, 24005, `{"protocol":"future-cell"}`)
	check(other, 24005, "tcp", fresh)
	check(other, 24005, "udp")
	link(fresh, other, 5, 24006, `{}`)
	check(other, 24006, "tcp", fresh)
	check(other, 24006, "udp")
	link(fresh, other, 6, 24007, `{"protocol":"tuic"}`)
	check(other, 24007, "udp", fresh)
	check(other, 24007, "tcp")
}
