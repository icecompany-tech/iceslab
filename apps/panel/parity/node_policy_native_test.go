package parity_test

import (
	"github.com/google/uuid"
	"testing"
)

func TestNativeNodePolicyWrites(t *testing.T) {
	withNativeOperator(t, func(f nativeOperator) {
		ctx, pool, admin, call := f.ctx, f.pool, f.admin, f.call
		reader := f.token(`["node-policies:read"]`, nil)
		writer := f.token(`["node-policies:write"]`, nil)
		selected := f.token(`["node-policies:write"]`, `["DELETE /api/node-policies/:id"]`)
		const base = "/api/node-policies"
		name := uuid.NewString()
		body := "{\"name\":\"" + name + "\"}"
		for _, tc := range []struct {
			k string
			n int
		}{{"", 401}, {reader, 403}, {selected, 403}} {
			c, _ := call("POST", base, tc.k, body)
			if c != tc.n {
				t.Fatalf("authorization got %d want %d", c, tc.n)
			}
		}
		code, created := call("POST", base, writer, body)
		if code != 201 {
			t.Fatal(code, created)
		}
		id := created["id"].(string)
		defer func() { _, _ = pool.Exec(ctx, "DELETE FROM node_policies WHERE id=$1", id) }()
		if c, _ := call("PUT", base+"/"+id, selected, "{}"); c != 403 {
			t.Fatal(c)
		}
		if c, _ := call("PUT", base+"/"+id, writer, `{"rules":[{"action":{"kind":"block"}}]}`); c != 200 {
			t.Fatal(c)
		}
		if c, v := call("GET", base+"/"+id, reader, ""); c != 200 || len(v["rules"].([]any)) != 1 {
			t.Fatal(c, v)
		}
		if c, _ := call("DELETE", base+"/"+id, selected, ""); c != 204 {
			t.Fatal(c)
		}
		var audits int
		if e := pool.QueryRow(ctx, "SELECT count(*) FROM admin_audit_events WHERE target_id=$1 AND actor_kind='api_token' AND actor_id=$2 AND outcome='ok'", id, admin).Scan(&audits); e != nil || audits != 3 {
			t.Fatal("actor/audit mismatch", audits, e)
		}

	})
}
