package snapshot_test

import (
	"testing"

	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/render"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/snapshot"
)

func TestReadAWGPeersForPreparedProfiles(t *testing.T) {
	ctx, tx, exec := projectionTables(t)
	exec(`CREATE TEMP TABLE users AS SELECT * FROM public.users WITH NO DATA`)
	exec(`CREATE TEMP TABLE amneziawg_peers AS SELECT * FROM public.amneziawg_peers WITH NO DATA`)
	exec(`CREATE TEMP TABLE group_members AS SELECT * FROM public.group_members WITH NO DATA`)
	exec(`CREATE TEMP TABLE group_profiles AS SELECT * FROM public.group_profiles WITH NO DATA`)
	exec(`CREATE TEMP TABLE group_hosts AS SELECT * FROM public.group_hosts WITH NO DATA`)
	user, deleted, ready, pending := uuid.New(), uuid.New(), uuid.New(), uuid.New()
	exec(`INSERT INTO users(id, deleted_at) VALUES ($1, NULL), ($2, now())`, user, deleted)
	exec(`INSERT INTO amneziawg_peers(profile_id,user_id,ip) VALUES ($1,$3,'10.0.0.2'), ($1,$4,'10.0.0.3'), ($2,$3,'10.0.1.2')`, ready, pending, user, deleted)
	hostID, binding, squadA, squadB := uuid.New(), uuid.New(), uuid.New(), uuid.New()
	exec(`INSERT INTO profile_node_bindings(id,profile_id) VALUES ($1,$2)`, binding, ready)
	exec(`INSERT INTO hosts(id,binding_id) VALUES ($1,$2)`, hostID, binding)
	host := snapshot.DirectHost{ID: hostID.String(), ProfileID: ready.String(), Extra: &render.ClientLinkOptions{Kind: "amneziawg"}}
	hosts := []snapshot.DirectHost{host, host, {ProfileID: pending.String(), Extra: &render.ClientLinkOptions{Kind: "awg-pending"}}}
	got, err := snapshot.ReadAWGPeers(ctx, tx, hosts)
	want := snapshot.AWGPeer{UserID: user.String(), ProfileID: ready.String()}
	if err != nil || len(got) != 1 || got[0] != want {
		t.Fatal("invalid projection of allocated peers")
	}
	checkIP := func(want string) {
		t.Helper()
		peers, err := snapshot.ReadAWGPeers(ctx, tx, hosts)
		if err != nil || len(peers) != 1 || peers[0].IP != want {
			t.Fatal("incorrect same-squad peer visibility")
		}
	}
	exec(`INSERT INTO group_members(group_id,user_id) VALUES ($1,$3),($2,$3)`, squadA, squadB, user)
	exec(`INSERT INTO group_profiles(group_id,profile_id) VALUES ($1,$2)`, squadA, ready)
	checkIP("10.0.0.2")
	exec(`INSERT INTO group_hosts(group_id,host_id) VALUES ($1,$3),($2,$4)`, squadA, squadB, uuid.New(), hostID)
	checkIP("")
	exec(`INSERT INTO group_profiles(group_id,profile_id) VALUES ($1,$2)`, squadB, ready)
	checkIP("10.0.0.2")
	// Both groups grant the host and profile; a chain gate is personal to each group.
	// Give group A a matching pin alongside its unrelated one.
	exec(`INSERT INTO group_hosts(group_id,host_id) VALUES ($1,$2)`, squadA, hostID)
	gate := uuid.New()
	hosts[0].ChainGate = gate.String()
	hosts[1].ChainGate = gate.String()
	exec(`INSERT INTO group_cascades_off(group_id,cascade_id) VALUES ($1,$2)`, squadA, gate)
	checkIP("10.0.0.2") // B still reaches this same entrance.
	exec(`INSERT INTO group_cascades_off(group_id,cascade_id) VALUES ($1,$2)`, squadB, gate)
	checkIP("") // Retain the allocation relation for v1 readers.
	exec(`DELETE FROM group_hosts WHERE group_id=$1`, squadA)
	checkIP("") // An unrestricted host list cannot bypass the cascade gate.
	otherHost := uuid.New()
	exec(`INSERT INTO hosts(id,binding_id) VALUES ($1,$2)`, otherHost, binding)
	direct := host
	direct.ID = otherHost.String()
	hosts = append(hosts, direct)
	checkIP("10.0.0.2") // Group A can reach a separate direct host of the profile.
	exec(`INSERT INTO group_hosts(group_id,host_id) VALUES ($1,$2)`, squadA, hostID)
	checkIP("") // The alternate host is now outside both groups' host grants.
	exec(`DELETE FROM group_cascades_off WHERE group_id=$1`, squadB)
	checkIP("10.0.0.2")
	exec(`UPDATE amneziawg_peers SET ip='no-peer-address' WHERE profile_id=$1`, ready)
	checkIP("")
	exec(`DELETE FROM amneziawg_peers WHERE profile_id=$1 AND user_id=$2`, ready, user)
	got, err = snapshot.ReadAWGPeers(ctx, tx, hosts)
	if err != nil || len(got) != 0 {
		t.Fatal("removed allocation still visible")
	}
}
