package parity_test

import (
	"testing"

	"github.com/google/uuid"
)

// The production stand writes membership intentions and the edit in one transaction.
func TestNativeHostUpdate(t *testing.T) {
	withNativeOperator(t, func(f nativeOperator) {
		n, p, b, h, peer := uuid.New(), uuid.New(), uuid.New(), uuid.New(), uuid.New()
		f.exec("insert into nodes(id,name,address,heartbeat_secret,updated_at) values($1,$2,$3,$4,now())", n, n.String(), n.String()+".invalid", []byte("fixture"))
		defer func() {
			_, _ = f.pool.Exec(f.ctx, "delete from panel.river_job where args->>'nodeId'=$1", n.String())
			_, _ = f.pool.Exec(f.ctx, "delete from profile_node_bindings where node_id=$1", n)
			_, _ = f.pool.Exec(f.ctx, "delete from nodes where id=$1", n)
			_, _ = f.pool.Exec(f.ctx, "delete from profiles where id=$1", p)
		}()
		f.exec(`insert into profiles(id,name,protocol,config) values($1,$2,'xray','{"network":"raw","security":"none","subprotocol":"vless"}')`, p, p.String())
		f.exec("insert into profile_node_bindings(id,profile_id,node_id,port,transport) values($1,$2,$3,6101,'tcp')", b, p, n)
		f.exec("insert into hosts(id,binding_id,remark,updated_at) values($1,$3,'control',now()),($2,$3,'sibling',now())", h, peer, b)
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
		c, v = f.call("PUT", "/api/hosts/"+peer.String(), writer, `{"port":6102,"portOverride":6102}`)
		if c != 200 || v["portOverride"] != nil {
			t.Fatal(c, v)
		}
		var ok bool
		err := f.pool.QueryRow(f.ctx, `select desired_revision=2 and (select count(*) from panel.river_job where kind='apply_node_inbounds' and args->>'nodeId'=$2)=2
 and (select count(*) from profile_node_bindings where node_id=$1)=1 and (select count(*) from hosts h join profile_node_bindings b on b.id=h.binding_id where b.node_id=$1 and b.port=6102)=2 from nodes where id=$1`, n, n.String()).Scan(&ok)
		if err != nil || !ok {
			t.Fatal("persisted listener, siblings, revision or River intents differ", err)
		}
	})
}
