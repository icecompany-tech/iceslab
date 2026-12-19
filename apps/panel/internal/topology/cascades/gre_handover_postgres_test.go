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
	fleet "github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/contract"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/topology/cascades/input"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/topology/cascades/sqlcgen"
	wire "github.com/icecompany-tech/iceslab/packages/contract"
	"github.com/jackc/pgx/v5/pgxpool"
)

func TestGREHandoverWorkerPostgres(t *testing.T) {
	db := newGREPostgresFixture(t)
	ctx := t.Context()
	seedGRECascadeTables(t, db)
	w := NewWriter(db, WriterDependencies{})
	q := sqlcgen.New(db)
	for index, name := range []string{
		"promotes after restart", "refuses old agent", "prepare refusal preserves incumbent", "lost activation reply fences both ends",
		"late optional grant renews plain", "late cascade entry policy prevents renewal", "late endpoint policy prevents renewal",
		"multiprotocol renews", "refuses missing multiprotocol", "switch protocol removes before restart",
	} {
		t.Run(name, func(t *testing.T) {
			cascade, from, to, position, direction := uuid.New(), uuid.New(), uuid.New(), uuid.New(), uuid.New()
			var version time.Time
			if err := db.QueryRow(ctx, "INSERT INTO cascades (id, name) VALUES ($1, $2) RETURNING updated_at", cascade, cascade.String()).Scan(&version); err != nil {
				t.Fatal(err)
			}
			protocol := "shadowsocks"
			if name == "multiprotocol renews" || name == "refuses missing multiprotocol" {
				protocol = "vless"
			}
			seeds := []struct {
				sql  string
				args []any
			}{
				{"INSERT INTO cascade_positions VALUES ($1,$2,0,'xray',$3,NULL)", []any{position, cascade, protocol}},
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
			if protocol != "shadowsocks" {
				active.Protocol = protocol
			}
			for i := range active.Acks {
				active.Acks[i] = &wire.GREACK{GREIdentity: active.identity(i), Phase: wire.GREActivated, ExpiresAt: &until}
			}
			if _, err := w.editGREAttempt(ctx, a.LinkID, at, func(_ context.Context, _ *sqlcgen.Queries, _ GREAllocation, s *greAttemptState) error {
				*s = active
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			switch name {
			case "late optional grant renews plain":
				seedGRELateUserGrant(t, w, from)
				assertGREAdmissionCode(t, checkGREPolicies(ctx, q, grePolicyScope{cascade: cascade, direction: direction,
					pair: nodePair{from: from, to: to}, entryProtocol: "xray"}, map[string]any{}), "GRE_POLICY_UNSUPPORTED")
			case "late cascade entry policy prevents renewal":
				// Leave the topology version untouched to test the policy check
				// itself rather than the separate topology revision fence.
				if _, err := db.Exec(ctx, `UPDATE cascades SET entry_policy_id = $1 WHERE id = $2`, uuid.New(), cascade); err != nil {
					t.Fatal(err)
				}
			case "late endpoint policy prevents renewal":
				policy := uuid.New()
				if _, err := db.Exec(ctx, `INSERT INTO nodes (id, policy_id) VALUES ($1, $2)`, to, policy); err != nil {
					t.Fatal(err)
				}
				if _, err := db.Exec(ctx, `INSERT INTO node_policy_rules VALUES ($1, true, 'block')`, policy); err != nil {
					t.Fatal(err)
				}
			}
			left, _ := a.GREMaterials(from)
			right, _ := a.GREMaterials(to)
			agents := &greHandoverAgents{t: t, now: at, incumbent: active, serving: map[uuid.UUID]wire.ChainGRETunnel{from: left, to: right},
				admitted: make(map[uuid.UUID]wire.GREAdmittedIntent), proofs: make(map[uuid.UUID]wire.GREProofBundle)}
			if name == "refuses old agent" {
				agents.oldNode = to
			}
			if name == "refuses missing multiprotocol" {
				agents.noMulti = from
			}
			if name == "switch protocol removes before restart" {
				checkGREProtocolReplacement(t, w, cascade, a, position, direction, active, agents)
				return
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
			case "promotes after restart", "late optional grant renews plain", "multiprotocol renews":
				if err != nil || !progress.Ready || progress.renewing || row.Withdrawn || row.Revision != candidate || len(agents.commands) != 6 {
					t.Fatalf("renewal barrier: commands=%d ready=%t revision=%d err=%v", len(agents.commands), progress.Ready, row.Revision, err)
				}
				if name == "late optional grant renews plain" {
					for _, node := range []uuid.UUID{from, to} {
						material, expires, err := NewDBStore(db).ActiveGREEndpoint(ctx, cascade, from, to, node, 1, ids, until)
						if err != nil || material.Revision != strconv.FormatInt(candidate, 10) || !expires.After(until) {
							t.Fatalf("renewed drawing did not outlive the incumbent lease: %v", err)
						}
						original, err := a.GREMaterials(node)
						original.Revision = material.Revision
						if err != nil || original != material {
							t.Fatal("late grant changed the plain GRE material")
						}
					}
				}
			case "late cascade entry policy prevents renewal", "late endpoint policy prevents renewal":
				if err != nil || progress.renewing || row.Revision != a.Revision || len(agents.commands) != 0 {
					t.Fatalf("mandatory policy allowed successor dispatch: commands=%d revision=%d err=%v", len(agents.commands), row.Revision, err)
				}
				expired := until.Add(time.Millisecond)
				agents.now = expired
				removed, err := restarted.runGRELink(ctx, agents, a.LinkID, true, func() time.Time { return expired })
				row, readErr := q.FindGREAllocation(ctx, a.LinkID)
				if err != nil || readErr != nil || removed.Phase != wire.GRERemoved || removed.Ready || !row.Withdrawn || len(agents.serving) != 0 {
					t.Fatalf("mandatory policy allowed reopening after expiry: phase=%s withdrawn=%t err=%v read=%v", removed.Phase, row.Withdrawn, err, readErr)
				}
			case "refuses old agent", "refuses missing multiprotocol":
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

func seedGRELateUserGrant(t *testing.T, w *Writer, entry uuid.UUID) {
	t.Helper()
	group, user, profile, binding, host, policy := uuid.New(), uuid.New(), uuid.New(), uuid.New(), uuid.New(), uuid.New()
	for _, step := range []struct {
		sql  string
		args []any
	}{
		{`INSERT INTO route_policies VALUES ($1, 'late-grant', 1, '{}', '{}')`, []any{policy}},
		{`INSERT INTO group_route_policies VALUES ($1, $2)`, []any{group, policy}},
		{`INSERT INTO users VALUES ($1, 'active', NULL, NULL)`, []any{user}},
		{`INSERT INTO group_members VALUES ($1, $2)`, []any{group, user}},
		{`INSERT INTO profiles VALUES ($1, true, 'xray')`, []any{profile}},
		{`INSERT INTO profile_node_bindings VALUES ($1, $2, $3, true)`, []any{binding, profile, entry}},
		{`INSERT INTO hosts VALUES ($1, $2, true)`, []any{host, binding}},
		{`INSERT INTO group_profiles VALUES ($1, $2)`, []any{group, profile}},
	} {
		if _, err := w.db.Exec(t.Context(), step.sql, step.args...); err != nil {
			t.Fatal(err)
		}
	}
}

type greHandoverAgents struct {
	t         *testing.T
	now       time.Time
	incumbent greAttemptState
	oldNode   uuid.UUID
	noMulti   uuid.UUID
	fail      wire.GREPhase
	serving   map[uuid.UUID]wire.ChainGRETunnel
	admitted  map[uuid.UUID]wire.GREAdmittedIntent
	proofs    map[uuid.UUID]wire.GREProofBundle
	commands  []wire.GRECommand
}

func checkGREProtocolReplacement(t *testing.T, w *Writer, cascade uuid.UUID, a GREAllocation, position, direction uuid.UUID, active greAttemptState, agents *greHandoverAgents) {
	t.Helper()
	ctx := t.Context()
	err := beginCascadeTx(ctx, w.db, func(tx cascadeTx) error {
		q := sqlcgen.New(tx)
		if _, err := q.LockCascade(ctx, cascade); err != nil {
			return fmt.Errorf("lock fixture cascade: %w", err)
		}
		parts, err := NewDBStore(tx).Parts(ctx, []uuid.UUID{cascade})
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, "INSERT INTO nodes (id, address) VALUES ($1, $2), ($3, $4)", a.From, a.FromOuter, a.To, a.ToOuter); err != nil {
			return fmt.Errorf("seed fixture addresses: %w", err)
		}
		if _, err := tx.Exec(ctx, "UPDATE cascade_positions SET link_protocol='tuic' WHERE id=$1", position); err != nil {
			return fmt.Errorf("edit fixture transport: %w", err)
		}
		req := TopologyMaterialRequest{CascadeID: cascade, Mode: "chain", Enabled: true,
			Positions: []input.Position{{NodeIDs: []uuid.UUID{a.From}, EntryProtocol: new("xray"), LinkProtocol: new("tuic")}},
			DirectionPlans: []DirectionPlan{{ID: direction, Tag: 1, Input: input.Direction{NodeIDs: []uuid.UUID{a.To},
				LinkParams: &input.LinkParams{Underlay: new("gre")}}}},
		}
		return reconcileEditedGRE(ctx, tx, q, req, parts[cascade])
	})
	if err != nil {
		t.Fatal(err)
	}
	q := sqlcgen.New(w.db)
	next, err := q.FindGREAllocation(ctx, a.LinkID)
	if err != nil || next.Revision <= a.Revision || next.Withdrawn || next.Mtu != a.MTU {
		t.Fatalf("protocol edit did not reserve a higher revision: %v", err)
	}
	if _, _, err := NewDBStore(w.db).ActiveGREEndpoint(ctx, cascade, a.From, a.To, a.From, 1, active.Generations, agents.now); !errors.Is(err, ErrGREMaterialChanged) {
		t.Fatalf("protocol edit exposed old activated proof: %v", err)
	}
	removed, err := w.runGRELink(ctx, agents, a.LinkID, true, func() time.Time { return agents.now })
	if err != nil || removed.Phase != wire.GRERemoved || len(agents.commands) != 2 ||
		agents.commands[0].Command != wire.GRERemove || agents.commands[1].Command != wire.GRERemove {
		t.Fatalf("protocol edit did not remove both old ends: commands=%d err=%v", len(agents.commands), err)
	}
	agents.noMulti = a.To
	if err := w.startPendingGRE(ctx, agents, a.LinkID); !errors.Is(err, ErrGREMaterialChanged) {
		t.Fatalf("replacement admitted one old agent: %v", err)
	}
	agents.noMulti = uuid.Nil
	if err := w.startPendingGRE(ctx, agents, a.LinkID); err != nil {
		t.Fatalf("replacement did not start with two compatible agents: %v", err)
	}
	progress, err := w.ResumeGREAttempt(ctx, a.LinkID, active.Generations, agents.now)
	if err != nil || progress.Phase != wire.GREPrepare || progress.protocol != "tuic" || len(progress.Commands) != 2 {
		t.Fatalf("replacement attempt failed to pin the new transport: %v", err)
	}
	if progress.Commands[0].Intent.Predecessor != nil || progress.Commands[0].Revision == agents.commands[0].Revision {
		t.Fatal("replacement reused the removed attempt")
	}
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
		facts[node] = fleet.CascadeCapability{GRETunnelV1: true, GREApplyV1: true, GRERenewalV1: node != a.oldNode, GREMultiProtocolV1: node != a.noMulti, Engines: []string{"singbox"}, ChainEngine: "singbox"}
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

func seedGRECascadeTables(t *testing.T, db *pgxpool.Pool) {
	t.Helper()
	_, err := db.Exec(t.Context(), `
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
}
