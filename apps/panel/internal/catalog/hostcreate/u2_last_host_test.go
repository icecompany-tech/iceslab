package hostcreate

import (
	"context"
	"errors"
	"testing"

	"github.com/google/uuid"
)

// TestLastHostAtomicCleanup covers U2: removing the last selected host of one
// squad must be refused when the same profile still has hosts on other
// bindings. The refusal must leave both squads, users, catalog rows, and work
// state unchanged.
func TestLastHostAtomicCleanup(t *testing.T) {
	f := setup(t)
	profile := f.profile(t, "xray", nil, nil, `{}`)
	hostA, err := f.create(t, profile, 24443, nil)
	if err != nil {
		t.Fatal("create selected host A", err)
	}
	hostB, err := f.create(t, profile, 24444, nil)
	if err != nil {
		t.Fatal("create host B on another binding", err)
	}

	squadA, squadB := uuid.New(), uuid.New()
	userA, userB := uuid.New(), uuid.New()
	nameA, nameB := f.pref+"-u2-a", f.pref+"-u2-b"
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := f.db.Exec(t.Context(), query, args...); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() {
		ctx := context.Background()
		for _, query := range []string{
			"DELETE FROM group_hosts WHERE group_id = ANY($1::uuid[])",
			"DELETE FROM group_members WHERE group_id = ANY($1::uuid[])",
			"DELETE FROM group_profiles WHERE group_id = ANY($1::uuid[])",
			"DELETE FROM users WHERE id = ANY($1::uuid[])",
			"DELETE FROM groups WHERE id = ANY($1::uuid[])",
		} {
			ids := []uuid.UUID{squadA, squadB}
			if query == "DELETE FROM users WHERE id = ANY($1::uuid[])" {
				ids = []uuid.UUID{userA, userB}
			}
			if _, err := f.db.Exec(ctx, query, ids); err != nil {
				t.Error("clean U2 squad fixture", err)
			}
		}
	})
	exec("INSERT INTO groups(id,name,updated_at) VALUES($1,$2,now()),($3,$4,now())", squadA, nameA, squadB, nameB)
	exec(`INSERT INTO users(id,short_id,username,status,subscription_token,hysteria_password,amneziawg_private_key,amneziawg_public_key,naive_password,xray_uuid,updated_at)
        VALUES($1,$2,$3,'active',$4,'fixture','fixture','fixture','fixture',$5,now()),
              ($6,$7,$8,'active',$9,'fixture','fixture','fixture','fixture',$10,now())`,
		userA, userA.String()[:8], userA.String(), uuid.NewString(), uuid.New(),
		userB, userB.String()[:8], userB.String(), uuid.NewString(), uuid.New())
	exec("INSERT INTO group_profiles(group_id,profile_id) VALUES($1,$3),($2,$3)", squadA, squadB, profile)
	exec("INSERT INTO group_members(group_id,user_id) VALUES($1,$3),($2,$4)", squadA, squadB, userA, userB)
	exec("INSERT INTO group_hosts(group_id,host_id) VALUES($1,$3),($2,$4)", squadA, squadB, hostA.ID, hostB.ID)

	var before struct {
		hosts, bindings, jobs, desired int
	}
	if err := f.db.QueryRow(t.Context(), `
		SELECT
		  (SELECT count(*) FROM hosts h JOIN profile_node_bindings b ON b.id=h.binding_id WHERE b.profile_id=$1),
		  (SELECT count(*) FROM profile_node_bindings WHERE profile_id=$1),
		  (SELECT count(*) FROM panel.river_job),
		  (SELECT desired_revision FROM nodes WHERE id=$2)`, profile, f.node).
		Scan(&before.hosts, &before.bindings, &before.jobs, &before.desired); err != nil {
		t.Fatal("read U2 baseline", err)
	}
	if before.hosts != 2 || before.bindings != 2 {
		t.Fatalf("fixture must have two hosts on two bindings: hosts=%d bindings=%d", before.hosts, before.bindings)
	}

	w := NewWriter(f.db, f)
	err = w.Delete(t.Context(), hostA.ID, hostA.ID.String())
	var refusal *Refusal
	if !errors.As(err, &refusal) || refusal.Status != 409 || refusal.Body["error"] != "HOST_SELECTION_REQUIRED" {
		t.Fatalf("last selected host refusal: status/code mismatch: %v", err)
	}

	var after struct {
		hosts, bindings, jobs, desired, selectedA, selectedB, members, profiles int
	}
	if err := f.db.QueryRow(t.Context(), `
		SELECT
		  (SELECT count(*) FROM hosts h JOIN profile_node_bindings b ON b.id=h.binding_id WHERE b.profile_id=$1),
		  (SELECT count(*) FROM profile_node_bindings WHERE profile_id=$1),
		  (SELECT count(*) FROM panel.river_job),
		  (SELECT desired_revision FROM nodes WHERE id=$2),
		  (SELECT count(*) FROM group_hosts WHERE group_id=$3 AND host_id=$4),
		  (SELECT count(*) FROM group_hosts WHERE group_id=$5 AND host_id=$6),
		  (SELECT count(*) FROM group_members WHERE group_id=$3 AND user_id=$7) +
		    (SELECT count(*) FROM group_members WHERE group_id=$5 AND user_id=$8),
		  (SELECT count(*) FROM group_profiles WHERE group_id=$3 AND profile_id=$1) +
		    (SELECT count(*) FROM group_profiles WHERE group_id=$5 AND profile_id=$1)`,
		profile, f.node, squadA, hostA.ID, squadB, hostB.ID, userA, userB).
		Scan(&after.hosts, &after.bindings, &after.jobs, &after.desired, &after.selectedA, &after.selectedB, &after.members, &after.profiles); err != nil {
		t.Fatal("read U2 refusal state", err)
	}
	if after.hosts != before.hosts || after.bindings != before.bindings || after.jobs != before.jobs || after.desired != before.desired {
		t.Fatalf("refusal changed catalog/work state: hosts=%d bindings=%d jobs=%d desired=%d", after.hosts, after.bindings, after.jobs, after.desired)
	}
	if after.selectedA != 1 || after.selectedB != 1 || after.members != 2 || after.profiles != 2 {
		t.Fatalf("refusal changed control squads/users: selectedA=%d selectedB=%d members=%d profiles=%d", after.selectedA, after.selectedB, after.members, after.profiles)
	}

	// Once the squad explicitly drops its host selection, the same catalog
	// deletion is allowed. This is the positive control for the refusal above.
	exec("DELETE FROM group_profiles WHERE group_id=$1", squadA)
	exec("DELETE FROM group_hosts WHERE group_id=$1 AND host_id=$2", squadA, hostA.ID)
	if err := w.Delete(t.Context(), hostA.ID, hostA.ID.String()); err != nil {
		t.Fatalf("delete after explicit squad selection removal: %v", err)
	}
	var remainingHosts, remainingBindings, selectedB, remainingProfiles int
	if err := f.db.QueryRow(t.Context(), `
		SELECT
		  (SELECT count(*) FROM hosts h JOIN profile_node_bindings b ON b.id=h.binding_id WHERE b.profile_id=$1),
		  (SELECT count(*) FROM profile_node_bindings WHERE profile_id=$1),
		  (SELECT count(*) FROM group_hosts WHERE group_id=$2 AND host_id=$3),
		  (SELECT count(*) FROM group_profiles WHERE group_id=$2 AND profile_id=$1)`, profile, squadB, hostB.ID).
		Scan(&remainingHosts, &remainingBindings, &selectedB, &remainingProfiles); err != nil {
		t.Fatal("read U2 positive control", err)
	}
	if remainingHosts != 1 || remainingBindings != 1 || selectedB != 1 || remainingProfiles != 1 {
		t.Fatalf("explicit selection removal changed neighboring access: hosts=%d bindings=%d selectedB=%d profiles=%d", remainingHosts, remainingBindings, selectedB, remainingProfiles)
	}
}
