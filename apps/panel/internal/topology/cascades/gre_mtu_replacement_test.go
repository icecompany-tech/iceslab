package cascades

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"strconv"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/topology/cascades/sqlcgen"
	wire "github.com/icecompany-tech/iceslab/packages/contract"
)

func TestGREMTUReplacementAfterRemovalPostgres(t *testing.T) {
	db := newGREPostgresFixture(t)
	ctx := t.Context()
	_, err := db.Exec(ctx, `
CREATE TABLE cascade_hops(id uuid, cascade_id uuid, node_id uuid, position integer, entry_protocol text, link_protocol text);
CREATE TABLE cascade_positions(id uuid, cascade_id uuid, position integer, entry_protocol text, link_protocol text, link_params jsonb);
CREATE TABLE cascade_position_nodes(position_id uuid, node_id uuid);
CREATE TABLE cascade_directions(id uuid, cascade_id uuid, tag integer, country_code text, outbound_id uuid, link_protocol text, link_params jsonb, link_port integer);
CREATE TABLE cascade_direction_nodes(direction_id uuid, node_id uuid);
CREATE TABLE cascade_tunnels(cascade_id uuid, from_node_id uuid, to_node_id uuid, "index" integer, port integer);
CREATE TABLE cascade_links(cascade_id uuid, from_node_id uuid, to_node_id uuid, direction_tag integer);
`)
	if err != nil {
		t.Fatal(err)
	}
	w := NewWriter(db, WriterDependencies{})
	q := sqlcgen.New(db)
	for i, action := range []string{"replace", "replace during cleanup", "disable", "delete and recreate"} {
		t.Run(action, func(t *testing.T) {
			cascade, from, to, pos, dir := uuid.New(), uuid.New(), uuid.New(), uuid.New(), uuid.New()
			var version time.Time
			if err := db.QueryRow(ctx, "INSERT INTO cascades (id, name) VALUES ($1, $2) RETURNING updated_at", cascade, cascade.String()).Scan(&version); err != nil {
				t.Fatal(err)
			}
			seed := []struct {
				sql  string
				args []any
			}{
				{"INSERT INTO cascade_positions VALUES ($1,$2,0,'xray','shadowsocks',NULL)", []any{pos, cascade}},
				{"INSERT INTO cascade_position_nodes VALUES ($1,$2)", []any{pos, from}},
				{"INSERT INTO cascade_directions (id,cascade_id,tag,link_params) VALUES ($1,$2,1,'{\"underlay\":\"gre\",\"greMtu\":1410}')", []any{dir, cascade}},
				{"INSERT INTO cascade_direction_nodes VALUES ($1,$2)", []any{dir, to}},
				{"INSERT INTO cascade_links VALUES ($1,$2,$3,1)", []any{cascade, from, to}},
			}
			for _, statement := range seed {
				if _, err := db.Exec(ctx, statement.sql, statement.args...); err != nil {
					t.Fatal(err)
				}
			}
			intent := GREPairIntent{From: from, To: to, FromOuter: netip.MustParseAddr(fmt.Sprintf("198.51.100.%d", 10+2*i)),
				ToOuter: netip.MustParseAddr(fmt.Sprintf("198.51.100.%d", 11+2*i)), MTU: 1400}
			before, err := w.ReconcileGREMaterials(ctx, cascade, version, nil, []GREPairIntent{intent})
			if err != nil || len(before) != 1 {
				t.Fatalf("reserve initial allocation: %v", err)
			}
			a := before[0]
			now := time.Now().UTC()
			gens := GREGenerations{From: uuid.New(), To: uuid.New()}
			if _, err := w.StartGREAttempt(ctx, a.LinkID, uuid.New(), a.Revision, gens, now); err != nil {
				t.Fatal(err)
			}

			if action == "replace during cleanup" {
				old, err := w.ResumeGREAttempt(ctx, a.LinkID, gens, now.Add(wire.GREProofLifetime))
				if err != nil || len(old.Commands) != 2 {
					t.Fatalf("start old cleanup: %v", err)
				}
				r := old.Commands[0]
				if _, err := w.AcceptGREACK(ctx, r.NodeID, wire.GREACK{GREIdentity: r.GREIdentity, Phase: wire.GRERemoved}, now.Add(wire.GREProofLifetime)); err != nil {
					t.Fatal(err)
				}
				before, err = NewDBStore(db).GREAllocations(ctx, cascade)
				if err != nil {
					t.Fatal(err)
				}
				now = now.Add(wire.GREProofLifetime)
			}
			intent.MTU = 1410
			desired, err := w.ReconcileGREMaterials(ctx, cascade, version, before, []GREPairIntent{intent})
			if err != nil || len(desired) != 1 || desired[0].MTU != 1410 || desired[0].Withdrawn {
				t.Fatalf("revise MTU: %v", err)
			}
			remove, err := w.ResumeGREAttempt(ctx, a.LinkID, gens, now)
			if err != nil || remove.Phase != wire.GRERemove || remove.Ready || len(remove.Commands) != 2 {
				t.Fatalf("fence old material at both ends: %v", err)
			}
			for _, r := range remove.Commands {
				revision, parseErr := strconv.ParseInt(r.Revision, 10, 64)
				if parseErr != nil || revision <= desired[0].Revision || r.Intent.Material.MTU != 1400 || !r.Intent.RemoveOnly {
					t.Fatal("cleanup used the replacement's material or stale revision")
				}
			}
			ack := func(c GREDispatch) GREProgress {
				t.Helper()
				p, err := w.AcceptGREACK(ctx, c.NodeID, wire.GREACK{GREIdentity: c.GREIdentity, Phase: wire.GRERemoved}, now)
				if err != nil {
					t.Fatal(err)
				}
				return p
			}
			if p := ack(remove.Commands[0]); len(p.Commands) != 1 || p.Phase != wire.GRERemove {
				t.Fatal("one ACK completed the barrier")
			}
			row, err := q.FindGREAllocation(ctx, a.LinkID)
			if err != nil || !row.Withdrawn || row.Mtu != 1410 {
				t.Fatalf("replacement reopened before both remove ACKs: %v", err)
			}
			wantWithdrawn := false
			var finalACK <-chan error
			switch action {
			case "disable":
				wantWithdrawn = true
				finalACK = retireCascadeDuringGREACK(t, w, cascade, remove.Commands[1], now, false)
			case "delete and recreate":
				wantWithdrawn = true
				finalACK = retireCascadeDuringGREACK(t, w, cascade, remove.Commands[1], now, true)
				var newVersion time.Time
				fresh := uuid.New()
				if err := db.QueryRow(ctx, "INSERT INTO cascades (id,name) VALUES ($1,$2) RETURNING updated_at", fresh, cascade.String()).Scan(&newVersion); err != nil {
					t.Fatal(err)
				}
				newRows, err := w.ReconcileGREMaterials(ctx, fresh, newVersion, nil, []GREPairIntent{intent})
				if err != nil || len(newRows) != 1 || newRows[0].LinkID == a.LinkID {
					t.Fatalf("recreate did not receive separate identity: %v", err)
				}
			}
			if finalACK != nil {
				if err := <-finalACK; err != nil {
					t.Fatal(err)
				}
			} else if p := ack(remove.Commands[1]); p.Phase != wire.GRERemoved || p.Ready {
				t.Fatal("remove barrier did not complete")
			}
			final, err := q.FindGREAllocation(ctx, a.LinkID)
			if err != nil || final.Withdrawn != wantWithdrawn || final.Mtu != 1410 {
				t.Fatalf("unexpected replacement after both removal ACKs: revision=%d withdrawn=%t mtu=%d: %v",
					final.Revision, final.Withdrawn, final.Mtu, err)
			}
			if !wantWithdrawn {
				if final.Revision <= row.Revision {
					t.Fatal("replacement reused the removal revision")
				}
				pending, err := w.PendingGRELinks(ctx)
				if err != nil {
					t.Fatal(err)
				}
				found := false
				for _, id := range pending {
					found = found || id == a.LinkID
				}
				if !found {
					t.Fatal("replacement was not requeued")
				}
				if _, err := w.StartGREAttempt(ctx, a.LinkID, uuid.New(), final.Revision, gens, now); err != nil {
					t.Fatalf("successor after MTU change could not start: %v", err)
				}
			} else if _, err := w.StartGREAttempt(ctx, a.LinkID, uuid.New(), final.Revision, gens, now); !errors.Is(err, ErrGREMaterialChanged) {
				t.Fatalf("retired allocation accepted a new attempt: %v", err)
			}
		})
	}
}

func retireCascadeDuringGREACK(t *testing.T, w *Writer, cascade uuid.UUID, d GREDispatch, now time.Time, deleteCascade bool) <-chan error {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	t.Cleanup(cancel)
	tx, err := w.db.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background())
	q := sqlcgen.New(tx)
	if _, err := q.LockCascade(ctx, cascade); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		result, err := w.AcceptGREACK(ctx, d.NodeID, wire.GREACK{GREIdentity: d.GREIdentity, Phase: wire.GRERemoved}, now)
		if err == nil && (result.Phase != wire.GRERemoved || result.Ready) {
			err = errors.New("last remove ACK did not finish withdrawn")
		}
		done <- err
	}()
	for {
		var waiting bool
		if err := w.db.QueryRow(ctx, `SELECT EXISTS (
SELECT 1 FROM pg_stat_activity WHERE pid <> pg_backend_pid() AND datname=current_database()
  AND wait_event_type='Lock' AND query LIKE '%FROM cascades%FOR UPDATE%'
)`).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		if waiting {
			break
		}
		select {
		case err := <-done:
			t.Fatalf("last remove ACK bypassed the cascade lock: %v", err)
		case <-ctx.Done():
			t.Fatal("last remove ACK never waited for the cascade lock")
		case <-time.After(10 * time.Millisecond):
		}
	}
	if err := q.WithdrawCascadeGRE(ctx, cascade); err != nil {
		t.Fatal(err)
	}
	if deleteCascade {
		_, err = q.DeleteCascade(ctx, cascade)
	} else {
		_, err = tx.Exec(ctx, "UPDATE cascades SET enabled=false WHERE id=$1", cascade)
	}
	if err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	return done
}
