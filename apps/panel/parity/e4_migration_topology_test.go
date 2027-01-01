package parity_test

import (
	"testing"

	"github.com/google/uuid"
)

func t2714EmptyTopology(t *testing.T, f productAccessOperator) productAccessFixture {
	t.Helper()
	x := productAccessFixture{
		bindingA: uuid.New(), bindingB: uuid.New(), node: uuid.New(), group: uuid.New(), portA: 443, portB: 444,
	}
	profileA, profileB := uuid.New(), uuid.New()
	hostA, hostB := uuid.New(), uuid.New()
	f.cleanup(func() {
		f.exec("DELETE FROM group_profiles WHERE group_id=$1", x.group)
		f.exec("DELETE FROM groups WHERE id=$1", x.group)
		f.exec("DELETE FROM hosts WHERE id=ANY($1::uuid[])", []uuid.UUID{hostA, hostB})
		f.exec("DELETE FROM profile_node_bindings WHERE id=ANY($1::uuid[])", []uuid.UUID{x.bindingA, x.bindingB})
		f.exec("DELETE FROM profiles WHERE id=ANY($1::uuid[])", []uuid.UUID{profileA, profileB})
		f.exec("DELETE FROM nodes WHERE id=$1", x.node)
	})

	f.exec(`INSERT INTO nodes(id,name,address,status,heartbeat_secret,last_inbound_sync_at,updated_at)
		VALUES($1,$2,'127.0.0.1','online',decode('00','hex'),now(),now())`, x.node, "t27-empty-topology-"+x.node.String())
	f.exec("INSERT INTO groups(id,name,updated_at) VALUES($1,$2,now())", x.group, "t27-empty-topology-"+x.group.String())
	for _, item := range []struct {
		profile, binding, host uuid.UUID
		name                   string
		port                   int
	}{
		{profileA, x.bindingA, hostA, "t27-empty-topology-a", x.portA},
		{profileB, x.bindingB, hostB, "t27-empty-topology-b", x.portB},
	} {
		f.exec(`INSERT INTO profiles(id,name,protocol,config)
			VALUES($1,$2,'xray',$3::jsonb)`, item.profile, item.name, `{"subprotocol":"vless","security":"none","securityLayer":"none","flow":""}`)
		f.exec(`INSERT INTO profile_node_bindings(id,profile_id,node_id,port,transport)
			VALUES($1,$2,$3,$4,'tcp')`, item.binding, item.profile, x.node, item.port)
		f.exec(`INSERT INTO hosts(id,binding_id,remark,address_override,security_layer,updated_at)
			VALUES($1,$2,$3,'127.0.0.1','none',now())`, item.host, item.binding, item.name)
		f.exec("INSERT INTO group_profiles(group_id,profile_id) VALUES($1,$2)", x.group, item.profile)
	}
	var members int
	if err := f.pool.QueryRow(f.ctx, "SELECT count(*) FROM group_members WHERE group_id=$1", x.group).Scan(&members); err != nil || members != 0 {
		t.Fatal("empty topology unexpectedly contains group members")
	}
	return x
}
