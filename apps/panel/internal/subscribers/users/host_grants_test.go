package users_test

import (
	"context"
	"slices"
	"testing"

	"github.com/google/uuid"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/contract"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/squads"
)

func TestSquadGrantsIncludeEveryStoredHost(t *testing.T) {
	ctx := context.Background()
	tx, err := testPool(t).Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := tx.Exec(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	squad, node := uuid.NewString(), uuid.NewString()
	exec(`INSERT INTO groups (id,name,updated_at) VALUES ($1,$2,now())`, squad, "s-"+squad)
	exec(`INSERT INTO nodes (id,name,address,heartbeat_secret,updated_at) VALUES ($1,$2,($2::varchar || '.invalid'),$3,now())`, node, "n-"+node, []byte("fixture"))
	var profiles, hosts []string
	for i := 0; i < 2; i++ {
		profile, binding, host := uuid.NewString(), uuid.NewString(), uuid.NewString()
		profiles = append(profiles, profile)
		hosts = append(hosts, host)
		exec(`INSERT INTO profiles (id,name,protocol,config) VALUES ($1,$2,'xray','{}')`, profile, "p-"+profile)
		exec(`INSERT INTO profile_node_bindings (id,profile_id,node_id,port,transport) VALUES ($1,$2,$3,$4,'tcp')`, binding, profile, node, 20480+i)
		// A disabled host still narrows its squad even though it cannot be delivered.
		exec(`INSERT INTO hosts (id,binding_id,enabled,updated_at) VALUES ($1,$2,$3,now())`, host, binding, i == 0)
		exec(`INSERT INTO group_profiles (group_id,profile_id) VALUES ($1,$2)`, squad, profile)
		exec(`INSERT INTO group_hosts (group_id,host_id) VALUES ($1,$2)`, squad, host)
	}
	got, err := squads.NewReader(tx).SnapshotSquads(ctx)
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(got, func(row contract.SquadRecord) bool { return row.ID == squad })
	if i < 0 || got[i].HostGrant == nil {
		t.Fatal("missing squad grant")
	}
	slices.Sort(profiles)
	slices.Sort(hosts)
	if !slices.Equal(got[i].HostGrant.ProfileIDs, profiles) || !slices.Equal(got[i].HostGrant.HostIDs, hosts) {
		t.Fatal("incomplete or unordered grant records")
	}
}
