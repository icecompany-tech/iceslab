package cascades

import (
	"context"
	"errors"
	"net/netip"
	"strconv"
	"testing"
	"time"

	"github.com/google/uuid"
	fleet "github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/contract"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/topology/cascades/sqlcgen"
	wire "github.com/icecompany-tech/iceslab/packages/contract"
)

func TestGREHandoverWorkerPostgres(t *testing.T) {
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
	for index, name := range []string{"promotes after restart", "refuses old agent", "prepare refusal preserves incumbent", "lost activation reply fences both ends"} {
		t.Run(name, func(t *testing.T) {
			cascade, from, to, position, direction := uuid.New(), uuid.New(), uuid.New(), uuid.New(), uuid.New()
			var version time.Time
			if err := db.QueryRow(ctx, "INSERT INTO cascades (id, name) VALUES ($1, $2) RETURNING updated_at", cascade, cascade.String()).Scan(&version); err != nil {
				t.Fatal(err)
			}
			seeds := []struct {
				sql  string
				args []any
			}{
				{"INSERT INTO cascade_positions VALUES ($1,$2,0,'xray','shadowsocks',NULL)", []any{position, cascade}},
				{"INSERT INTO cascade_position_nodes VALUES ($1,$2)", []any{position, from}},
				{"INSERT INTO cascade_directions (id,cascade_id,tag,link_params) VALUES ($1,$2,1,'{\"underlay\":\"gre\",\"greMtu\":1400}')", []any{direction, cascade}},
				{"INSERT INTO cascade_direction_nodes VALUES ($1,$2)", []any{direction, to}},
				{"INSERT INTO cascade_links VALUES ($1,$2,$3,1)", []any{cascade, from, to}},
			}
			for _, seed := range seeds {
				if _, err := db.Exec(ctx, seed.sql, seed.args...); err != nil {
					t.Fatal(err)
				}
			}
			outer := byte(2*index + 10)
			rows, err := w.ReconcileGREMaterials(ctx, cascade, version, nil, []GREPairIntent{{From: from, To: to,
				FromOuter: netip.AddrFrom4([4]byte{198, 51, 100, outer}), ToOuter: netip.AddrFrom4([4]byte{198, 51, 100, outer + 1}), MTU: 1400}})
			if err != nil || len(rows) != 1 {
				t.Fatalf("reserve link: %v", err)
			}
			a := rows[0]
			ids := GREGenerations{From: uuid.New(), To: uuid.New()}
			at := time.Now().UTC()
			until := at.Add(10 * time.Second)
			active := greAttemptState{ID: uuid.New(), Allocation: a, Revision: a.Revision, Generations: ids,
				Phase: wire.GREActivated, Deadline: until, IntentUntil: until, TopologyVersion: version}
			for i := range active.Acks {
				active.Acks[i] = &wire.GREACK{GREIdentity: active.identity(i), Phase: wire.GREActivated, ExpiresAt: &until}
			}
			if _, err := w.editGREAttempt(ctx, a.LinkID, at, func(_ context.Context, _ *sqlcgen.Queries, _ GREAllocation, s *greAttemptState) error {
				*s = active
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			left, _ := a.GREMaterials(from)
			right, _ := a.GREMaterials(to)
			agents := &greHandoverAgents{t: t, now: at, incumbent: active, serving: map[uuid.UUID]wire.ChainGRETunnel{from: left, to: right},
				admitted: make(map[uuid.UUID]wire.GREAdmittedIntent), proofs: make(map[uuid.UUID]wire.GREProofBundle)}
			if name == "refuses old agent" {
				agents.oldNode = to
			}
			if name == "prepare refusal preserves incumbent" {
				agents.fail = wire.GREPrepare
			}
			if name == "lost activation reply fences both ends" {
				agents.fail = wire.GREActivate
			}
			if name == "promotes after restart" {
				progress, err := w.stageGREHandover(ctx, a.LinkID, ids, at)
				if err != nil || len(progress.Commands) != 2 {
					t.Fatalf("reserve successor: %v", err)
				}
				first := progress.Commands[0]
				if err := admitGREDispatch(ctx, agents, first); err != nil {
					t.Fatal(err)
				}
				ack, err := agents.SendGRECommand(ctx, first.NodeID, first.GRECommand, first.Deadline)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := w.acceptGREHandoverACK(ctx, first, ack, ids, at); err != nil {
					t.Fatal(err)
				}
			}
			restarted := NewWriter(db, WriterDependencies{})
			clock := func() time.Time { return at }
			progress, err := restarted.runGRELink(ctx, agents, a.LinkID, true, clock)
			row, readErr := q.FindGREAllocation(ctx, a.LinkID)
			if readErr != nil {
				t.Fatal(readErr)
			}
			candidate := a.Revision + 1
			switch name {
			case "promotes after restart":
				if err != nil || !progress.Ready || progress.renewing || row.Withdrawn || row.Revision != candidate || len(agents.commands) != 6 {
					t.Fatalf("renewal barrier: commands=%d ready=%t revision=%d err=%v", len(agents.commands), progress.Ready, row.Revision, err)
				}
			case "refuses old agent":
				if !errors.Is(err, ErrGREMaterialChanged) || progress.Ready || !row.Withdrawn || len(agents.commands) != 0 {
					t.Fatalf("changed capability admitted traffic work: ready=%t err=%v", progress.Ready, err)
				}
			case "prepare refusal preserves incumbent":
				if err == nil || !progress.Ready || !progress.renewing || row.Withdrawn || row.Revision != a.Revision {
					t.Fatalf("uncommitted stage displaced incumbent: ready=%t revision=%d err=%v", progress.Ready, row.Revision, err)
				}
				next, err := restarted.stageGREHandover(ctx, a.LinkID, ids, at)
				if err != nil || len(next.Commands) != 2 || next.Commands[0].Revision != strconv.FormatInt(candidate, 10) ||
					next.Commands[0].AttemptID != agents.commands[0].AttemptID || !next.Commands[0].Intent.ValidUntil.Equal(at.Add(wire.GREProofLifetime)) {
					t.Fatalf("retry did not retain candidate identity and expiry: %v", err)
				}
			case "lost activation reply fences both ends":
				if err == nil || progress.Ready || progress.Phase != wire.GRERemove || !row.Withdrawn || row.Revision <= candidate || len(progress.Commands) != 2 {
					t.Fatalf("ambiguous activation was not fenced: revision=%d ready=%t err=%v", row.Revision, progress.Ready, err)
				}
				for _, d := range progress.Commands {
					if d.Withdraws != candidate || !d.Intent.RemoveOnly || d.Intent.Predecessor != nil {
						t.Fatal("cleanup did not cover both allocated revisions")
					}
				}
				removed, err := restarted.runGRELink(ctx, agents, a.LinkID, true, clock)
				if err != nil || removed.Phase != wire.GRERemoved || removed.Ready || len(agents.serving) != 0 {
					t.Fatalf("cleanup after lost reply: %v", err)
				}
			}
		})
	}
}

type greHandoverAgents struct {
	t         *testing.T
	now       time.Time
	incumbent greAttemptState
	oldNode   uuid.UUID
	fail      wire.GREPhase
	serving   map[uuid.UUID]wire.ChainGRETunnel
	admitted  map[uuid.UUID]wire.GREAdmittedIntent
	proofs    map[uuid.UUID]wire.GREProofBundle
	commands  []wire.GRECommand
}

func (a *greHandoverAgents) ReadGREGeneration(_ context.Context, node uuid.UUID) (wire.GREGeneration, error) {
	return wire.GREGeneration{NodeID: node, Generation: a.identity(node).Generation}, nil
}

func (a *greHandoverAgents) identity(node uuid.UUID) wire.GREIdentity {
	if node == a.incumbent.Allocation.To {
		return a.incumbent.identity(1)
	}
	return a.incumbent.identity(0)
}

func (a *greHandoverAgents) GRECascadeCapabilities(_ context.Context, nodes []uuid.UUID) (map[uuid.UUID]fleet.CascadeCapability, error) {
	facts := make(map[uuid.UUID]fleet.CascadeCapability, len(nodes))
	for _, node := range nodes {
		facts[node] = fleet.CascadeCapability{GRETunnelV1: true, GREApplyV1: true, GRERenewalV1: node != a.oldNode, Engines: []string{"singbox"}, ChainEngine: "singbox"}
	}
	return facts, nil
}

func (a *greHandoverAgents) AdmitGREProof(_ context.Context, node uuid.UUID, p wire.GREProofBundle, _ time.Time) error {
	if p.NodeID != node || p.Generation != a.identity(node).Generation {
		a.t.Fatal("proof crossed node identity")
	}
	a.proofs[node] = p
	return nil
}

func (a *greHandoverAgents) AdmitGREIntent(_ context.Context, node uuid.UUID, intent wire.GREAdmittedIntent, _ time.Time) error {
	proof := a.proofs[node].Intents
	if len(proof) != 1 || !equalGRETestIntent(proof[0].Intent, intent) || intent.NodeID != node {
		a.t.Fatal("admission did not match verified local intent")
	}
	prior := a.identity(node)
	if !intent.RemoveOnly {
		original := a.serving[node]
		original.Revision = intent.Revision
		if intent.Predecessor == nil || *intent.Predecessor != (wire.GREPredecessor{Revision: prior.Revision, AttemptID: prior.AttemptID}) ||
			intent.Material != original || !intent.ValidUntil.Equal(a.now.Add(wire.GREProofLifetime)) {
			a.t.Fatal("staged admission changed serving material or its lease")
		}
	}
	a.admitted[node] = intent
	return nil
}

func equalGRETestIntent(a, b wire.GREAdmittedIntent) bool {
	if (a.Predecessor == nil) != (b.Predecessor == nil) || a.Predecessor != nil && *a.Predecessor != *b.Predecessor {
		return false
	}
	a.Predecessor, b.Predecessor = nil, nil
	return a == b
}

func (a *greHandoverAgents) SendGRECommand(_ context.Context, node uuid.UUID, command wire.GRECommand, deadline time.Time) (wire.GREACK, error) {
	a.commands = append(a.commands, command)
	intent := a.admitted[node]
	if command.GREIdentity != intent.GREIdentity || !a.now.Before(deadline) {
		a.t.Fatal("unadmitted or expired command")
	}
	ack := wire.GREACK{GREIdentity: command.GREIdentity}
	p := a.proofs[node].Peers
	expires := intent.ValidUntil
	switch command.Command {
	case wire.GREPrepare:
		ack.Phase = wire.GREPrepared
	case wire.GREProbe:
		if len(p) != 1 || p[0].Target != command.GREIdentity || p[0].ACK.Phase != wire.GREPrepared || p[0].ACK.NodeID != command.PeerNodeID {
			a.t.Fatal("missing peer prepare proof")
		}
		ack.Phase = wire.GREProbed
	case wire.GREActivate:
		if len(p) != 1 || p[0].Target != command.GREIdentity || p[0].ACK.Phase != wire.GREProbed || p[0].ACK.NodeID != command.PeerNodeID {
			a.t.Fatal("missing peer probe proof")
		}
		a.serving[node] = intent.Material
		ack.Phase = wire.GREActivated
	case wire.GRERemove:
		delete(a.serving, node)
		ack.Phase = wire.GRERemoved
		return ack, nil
	case wire.GREPrepared, wire.GREProbed, wire.GREActivated, wire.GRERemoved:
		a.t.Fatal("sent ACK as a command")
	}
	if command.Command == a.fail {
		return wire.GREACK{}, errors.New("synthetic lost response")
	}
	ack.ExpiresAt = &expires
	return ack, nil
}
