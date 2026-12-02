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
	user, deleted, ready, pending := uuid.New(), uuid.New(), uuid.New(), uuid.New()
	exec(`INSERT INTO users(id, deleted_at) VALUES ($1, NULL), ($2, now())`, user, deleted)
	exec(`INSERT INTO amneziawg_peers(profile_id,user_id,ip) VALUES ($1,$3,'10.0.0.2'), ($1,$4,'10.0.0.3'), ($2,$3,'10.0.1.2')`, ready, pending, user, deleted)
	host := snapshot.DirectHost{ProfileID: ready.String(), Extra: &render.ClientLinkOptions{Kind: "amneziawg"}}
	hosts := []snapshot.DirectHost{host, host, {ProfileID: pending.String(), Extra: &render.ClientLinkOptions{Kind: "awg-pending"}}}
	got, err := snapshot.ReadAWGPeers(ctx, tx, hosts)
	want := snapshot.AWGPeer{UserID: user.String(), ProfileID: ready.String()}
	if err != nil || len(got) != 1 || got[0] != want {
		t.Fatal("invalid projection of allocated peers")
	}
	exec(`DELETE FROM amneziawg_peers WHERE profile_id=$1 AND user_id=$2`, ready, user)
	got, err = snapshot.ReadAWGPeers(ctx, tx, hosts)
	if err != nil || len(got) != 0 {
		t.Fatal("removed allocation still visible")
	}
}
