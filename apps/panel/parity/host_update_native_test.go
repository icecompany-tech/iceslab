package parity_test

import (
	"github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/mirror"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/snapshot"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/squads"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/users"
	"github.com/jackc/pgx/v5"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
)

// The production stand writes membership intentions and the edit in one transaction.
func TestNativeHostUpdate(t *testing.T) {
	withNativeOperator(t, func(f nativeOperator) {
		n, p, b, h, peer := uuid.New(), uuid.New(), uuid.New(), uuid.New(), uuid.New()
		f.exec("insert into nodes(id,name,address,heartbeat_secret,status,updated_at) values($1,$2,$3,$4,'online',now())", n, n.String(), n.String()+".invalid", []byte("fixture"))
		defer func() {
			_, _ = f.pool.Exec(f.ctx, "delete from panel.river_job where args->>'nodeId'=$1", n.String())
			_, _ = f.pool.Exec(f.ctx, "delete from profile_node_bindings where node_id=$1", n)
			_, _ = f.pool.Exec(f.ctx, "delete from nodes where id=$1", n)
			_, _ = f.pool.Exec(f.ctx, "delete from profiles where id=$1", p)
		}()
		f.exec(`insert into profiles(id,name,protocol,config) values($1,$2,'xray','{"network":"raw","security":"none","subprotocol":"vless"}')`, p, p.String())
		f.exec("insert into profile_node_bindings(id,profile_id,node_id,port,transport) values($1,$2,$3,6101,'tcp')", b, p, n)
		f.exec("insert into hosts(id,binding_id,remark,address_override,updated_at) values($1,$3,'control','first.test',now()),($2,$3,'sibling','second.test',now())", h, peer, b)
		check := hostPortScope(t, f, p, h, peer)
		check("6101", "6101")
		reader := f.token(`["hosts:read"]`, nil)
		writer := f.token(`["hosts:write"]`, nil)
		path := "/api/hosts/" + h.String()
		for _, tc := range []struct {
			k    string
			code int
		}{{"", 401}, {reader, 403}} {
			if c, _ := f.call("PUT", path, tc.k, `{"remark":"n"}`); c != tc.code {
				t.Errorf("authorization got %d want %d", c, tc.code)
			}
		}
		if c, v := f.call("PUT", path, writer, `{"port":65536}`); c != 400 || v["error"] != "VALIDATION_ERROR" {
			t.Fatal(c, v)
		}
		if c, _ := f.call("PUT", "/api/hosts/"+uuid.NewString(), writer, `{}`); c != 404 {
			t.Fatal(c)
		}
		c, v := f.call("PUT", path, writer, `{"port":6102,"remark":"new","portMove":"host"}`)
		if c != 200 || v["remark"] != "new" || v["bindingId"] == b.String() || v["id"] != h.String() {
			t.Fatal(c, v)
		}
		check("6102", "6101")
		c, v = f.call("PUT", "/api/hosts/"+peer.String(), writer, `{"port":6102,"portOverride":6102}`)
		if c != 200 || v["portOverride"] != nil {
			t.Fatal(c, v)
		}
		check("6102", "6102")
		var ok bool
		err := f.pool.QueryRow(f.ctx, `select desired_revision=2 and (select count(*) from panel.river_job where kind='apply_node_inbounds' and args->>'nodeId'=$2)=2
 and (select count(*) from profile_node_bindings where node_id=$1)=1 and (select count(*) from hosts h join profile_node_bindings b on b.id=h.binding_id where b.node_id=$1 and b.port=6102)=2 from nodes where id=$1`, n, n.String()).Scan(&ok)
		if err != nil || !ok {
			t.Fatal("persisted listener, siblings, revision or River intents differ", err)
		}
	})
}

func hostPortScope(t *testing.T, f nativeOperator, p, h, peer uuid.UUID) func(string, string) {
	t.Helper()
	var tokens []string
	for _, host := range []uuid.UUID{h, peer} {
		g, u := uuid.New(), uuid.New()
		tok := uuid.NewString()
		tokens = append(tokens, tok)
		f.exec("insert into groups(id,name,updated_at) values($1,$2,now())", g, g.String())
		f.exec("insert into users(id,short_id,username,status,subscription_token,hysteria_password,amneziawg_private_key,amneziawg_public_key,naive_password,xray_uuid,updated_at) values($1,$2,$3,'active',$4,'hy','sk','pk','nv',$5,now())", u, u.String()[:12], u.String(), tok, uuid.New())
		f.exec("insert into group_members(group_id,user_id) values($1,$2)", g, u)
		f.exec("insert into group_profiles(group_id,profile_id) values($1,$2)", g, p)
		f.exec("insert into group_hosts(group_id,host_id) values($1,$2)", g, host)
		// withNativeOperator shuts the pool after the test callback. Keep scoped rows in its cleanup.
		f.cleanup(func() {
			_, _ = f.pool.Exec(f.ctx, "delete from groups where id=$1", g)
			_, _ = f.pool.Exec(f.ctx, "delete from users where id=$1", u)
		})
	}
	return func(first, second string) {
		t.Helper()
		var s snapshot.Snapshot
		err := pgx.BeginTxFunc(f.ctx, f.pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
			var err error
			if s.Users, err = users.NewReader(tx).SnapshotUsers(f.ctx); err != nil {
				return err
			}
			if s.Squads, err = squads.NewReader(tx).SnapshotSquads(f.ctx); err != nil {
				return err
			}
			if s.DirectSettings, err = snapshot.ReadDirectSettings(f.ctx, tx); err != nil {
				return err
			}
			s.DirectHosts, err = snapshot.ReadDirectHosts(f.ctx, tx)
			return err
		})
		if err != nil {
			t.Fatal("read fresh subscription", err)
		}
		m := mirror.New(kernel.FixedClock(time.Now()))
		if err := m.Apply("fixture", s, nil); err != nil {
			t.Fatal(err)
		}
		for i, expect := range []string{first, second} {
			raw, e := m.DirectBody(tokens[i], "raw")
			if e != nil || strings.Contains(raw, "\n") {
				t.Fatal("expected exactly one permitted link", i, e)
			}
			u, e := url.Parse(raw)
			if e != nil || u.Port() != expect || u.Hostname() != []string{"first.test", "second.test"}[i] {
				t.Fatal("unexpected client host or port", i, expect)
			}
		}
	}
}
