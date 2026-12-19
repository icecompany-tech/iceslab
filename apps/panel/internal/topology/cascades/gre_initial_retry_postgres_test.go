package cascades

import (
	"context"
	"errors"
	"net/netip"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	fleet "github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/contract"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/topology/cascades/input"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/topology/cascades/sqlcgen"
	wire "github.com/icecompany-tech/iceslab/packages/contract"
)

func TestGREInitialRetryPostgres(t *testing.T) {
	db := newGREPostgresFixture(t)
	seedGRECascadeTables(t, db)
	w := NewWriter(db, WriterDependencies{})
	q := sqlcgen.New(db)
	for index, scenario := range []string{
		"activates without another PUT", "health deadline before prepare", "second failure is terminal", "policy", "user policy",
		"disable", "delete", "direct", "generation during remove", "generation after remove",
		"capability after remove", "entry ownership after remove",
		"prepare refused", "probe refused", "proof refused", "response lost without a refusal",
		"generation during retry prepare",
	} {
		t.Run(scenario, func(t *testing.T) {
			ctx := t.Context()
			cascade, from, to, position, direction := uuid.New(), uuid.New(), uuid.New(), uuid.New(), uuid.New()
			var version time.Time
			if err := db.QueryRow(ctx, "INSERT INTO cascades (id,name) VALUES ($1,$2) RETURNING updated_at", cascade, cascade.String()).Scan(&version); err != nil {
				t.Fatal(err)
			}
			exec := func(sql string, args ...any) {
				t.Helper()
				if _, err := db.Exec(ctx, sql, args...); err != nil {
					t.Fatal(err)
				}
			}
			exec("INSERT INTO cascade_positions VALUES ($1,$2,0,'xray','vless',NULL)", position, cascade)
			exec("INSERT INTO cascade_position_nodes VALUES ($1,$2)", position, from)
			exec("INSERT INTO cascade_directions (id,cascade_id,tag,link_params) VALUES ($1,$2,1,'{\"underlay\":\"gre\"}')", direction, cascade)
			exec("INSERT INTO cascade_direction_nodes VALUES ($1,$2)", direction, to)
			exec("INSERT INTO cascade_links VALUES ($1,$2,$3,1)", cascade, from, to)
			last := byte(2*index + 20)
			rows, err := w.ReconcileGREMaterials(ctx, cascade, version, nil, []GREPairIntent{{From: from, To: to,
				FromOuter: netip.AddrFrom4([4]byte{198, 51, 100, last}), ToOuter: netip.AddrFrom4([4]byte{198, 51, 100, last + 1}), MTU: 1400}})
			if err != nil || len(rows) != 1 {
				t.Fatalf("reserve pair: %v", err)
			}
			link := rows[0].LinkID
			capable := fleet.CascadeCapability{GRETunnelV1: true, GREApplyV1: true, GRERenewalV1: true,
				GREMultiProtocolV1: true, ChainEngine: "singbox", Engines: []string{"singbox"}}
			agents := &greInitialRetryAgents{
				greProofFixture: &greProofFixture{
					fakeGREAgents: &fakeGREAgents{agents: map[uuid.UUID]*fakeGREAgent{
						from: {generation: uuid.New()}, to: {generation: uuid.New()},
					}},
					facts: map[uuid.UUID]fleet.CascadeCapability{from: capable, to: capable},
				},
				failNode: to, failPhase: wire.GREProbe, failure: context.DeadlineExceeded,
			}
			switch scenario {
			case "prepare refused":
				agents.failPhase, agents.failure = wire.GREPrepare, fleet.ErrGREAgentRefused
			case "probe refused":
				agents.failure = fleet.ErrGREAgentRefused
			case "proof refused":
				agents.failProof = true
				agents.failure = fleet.ErrGREAgentRefused
			case "response lost without a refusal":
				agents.failure = fleet.ErrAgentUnconfirmed
			case "health deadline before prepare":
				agents.healthDeadline = 2
			}
			progress, err := w.RunGRELinkWithProof(ctx, agents, link)
			if !errors.Is(err, agents.failure) {
				t.Fatalf("injected failure was not observed: %v", err)
			}
			first, err := readGREStartState(ctx, q, link)
			if scenario == "response lost without a refusal" {
				if err != nil || first.InitialRetry != nil || first.Phase != wire.GREProbe {
					t.Fatalf("unconfirmed response did not leave the original attempt pending: %v", err)
				}
				agents.failure = nil
				next, err := w.RunGRELinkWithProof(ctx, agents, link)
				final, readErr := readGREStartState(ctx, q, link)
				if err != nil || readErr != nil || !next.Ready || final.ID != first.ID ||
					final.Revision != first.Revision || !final.IntentUntil.Equal(first.IntentUntil) {
					t.Fatalf("replay changed identity, revision or lease: worker=%v read=%v", err, readErr)
				}
				return
			}
			if errors.Is(agents.failure, fleet.ErrGREAgentRefused) {
				if err != nil || first.InitialRetry != nil || first.Restart || progress.Phase != wire.GRERemove ||
					progress.Ready || len(progress.Commands) != 2 || first.Revision <= first.Allocation.Revision {
					t.Fatalf("explicit refusal did not schedule terminal removal: %v", err)
				}
				assertGRERefusalStopsReplays(t, w, agents, link)
				return
			}
			if err != nil || first.InitialRetry == nil || first.InitialRetry.Revision != 0 ||
				progress.Phase != wire.GRERemove || len(progress.Commands) != 2 || progress.Ready {
				t.Fatalf("interruption did not schedule fenced withdrawal: %v", err)
			}
			firstRemove := progress.Commands[0]
			if _, err := w.AcceptGREACK(ctx, firstRemove.NodeID,
				wire.GREACK{GREIdentity: firstRemove.GREIdentity, Phase: wire.GRERemoved}, time.Now().UTC()); err != nil {
				t.Fatal(err)
			}
			allocation, err := q.FindGREAllocation(ctx, link)
			if err != nil || !allocation.Withdrawn || allocation.Revision != first.Revision {
				t.Fatalf("one removal ACK reserved a new revision: %v", err)
			}
			switch scenario {
			case "policy":
				exec("UPDATE cascades SET entry_policy_id=$2 WHERE id=$1", cascade, uuid.New())
			case "user policy":
				seedGRELateUserGrant(t, w, from)
			case "disable":
				if err := w.UpdateFields(ctx, cascade, input.Update{EnabledSet: true}); err != nil {
					t.Fatal(err)
				}
			case "delete":
				exec("DELETE FROM cascades WHERE id=$1", cascade)
			case "direct":
				exec("UPDATE cascade_directions SET link_params='{\"underlay\":\"direct\"}' WHERE id=$1", direction)
			case "generation during remove":
				agents.agents[to].generation = uuid.New()
			}
			restarted := NewWriter(db, WriterDependencies{})
			progress, err = restarted.RunGRELinkWithProof(ctx, agents, link)
			if err != nil || progress.Phase != wire.GRERemoved || progress.Ready {
				t.Fatalf("did not finish both removals: %v", err)
			}
			reserved, err := q.FindGREAllocation(ctx, link)
			if err != nil {
				t.Fatal(err)
			}
			switch scenario {
			case "policy", "user policy", "disable", "delete", "direct", "generation during remove":
				assertGREInitialRetryTerminal(t, restarted, link)
				return
			}
			if reserved.Withdrawn || reserved.Revision <= first.Revision || reserved.Revision <= first.RevisionFloor {
				t.Fatal("both ACKs did not reserve a fresh fenced revision")
			}
			switch scenario {
			case "generation after remove":
				agents.agents[to].generation = uuid.New()
			case "capability after remove":
				capable.GREMultiProtocolV1 = false
				agents.facts[to] = capable
			case "entry ownership after remove":
				agents.owned = to
			}
			before := len(agents.calls)
			if scenario != "second failure is terminal" {
				agents.failure = nil
			}
			if scenario == "generation during retry prepare" {
				agents.changeAfter = wire.GREPrepare
			}
			progress, err = restarted.RunGRELinkWithProof(ctx, agents, link)
			switch scenario {
			case "activates without another PUT", "health deadline before prepare":
				if err != nil || progress.Phase != wire.GREActivated || !progress.Ready {
					t.Fatalf("retry did not activate: phase=%s err=%v", progress.Phase, err)
				}
				state, err := readGREStartState(ctx, q, link)
				if err != nil || state.ID == first.ID || state.Revision != reserved.Revision ||
					state.Acks[0] == nil || state.Acks[1] == nil || state.Generations != first.Generations {
					t.Fatalf("retry reused failed identity or missed an ACK: %v", err)
				}
			case "second failure is terminal":
				if !errors.Is(err, context.DeadlineExceeded) || progress.Phase != wire.GRERemove {
					t.Fatalf("second interruption did not fence: %v", err)
				}
				if _, err := restarted.RunGRELinkWithProof(ctx, agents, link); err != nil {
					t.Fatal(err)
				}
				assertGREInitialRetryTerminal(t, restarted, link)
			case "generation during retry prepare":
				if slices.ContainsFunc(agents.calls[before:], func(cmd wire.GRECommand) bool {
					return cmd.Command == wire.GREProbe || cmd.Command == wire.GREActivate
				}) {
					t.Fatal("command passed to the changed generation")
				}
				if err != nil || progress.Phase != wire.GRERemoved {
					t.Fatalf("generation change did not finish cleanup: %v", err)
				}
				assertGREInitialRetryTerminal(t, restarted, link)
			default:
				if err == nil || len(agents.calls) != before {
					t.Fatal("fresh admission did not refuse the retry before commands")
				}
				assertGREInitialRetryTerminal(t, restarted, link)
			}
		})
	}
}

func assertGREInitialRetryTerminal(t *testing.T, w *Writer, link uuid.UUID) {
	t.Helper()
	row, err := sqlcgen.New(w.db).FindGREAllocation(t.Context(), link)
	if err != nil || !row.Withdrawn {
		t.Fatalf("pair reopened: %v", err)
	}
	state, err := readGREStartState(t.Context(), sqlcgen.New(w.db), link)
	if err != nil || state.Phase != wire.GRERemoved {
		t.Fatalf("pair did not finish fenced: %v", err)
	}
	links, err := w.PendingGRELinks(t.Context())
	if err != nil || slices.Contains(links, link) {
		t.Fatalf("terminal attempt returned to the queue: %v", err)
	}
}

type greInitialRetryAgents struct {
	failProof       bool
	trafficCommands int
	*greProofFixture
	failNode, owned             uuid.UUID
	failPhase, changeAfter      wire.GREPhase
	failure                     error
	healthCalls, healthDeadline int
}

func (a *greInitialRetryAgents) GRECascadeCapabilities(ctx context.Context, nodes []uuid.UUID) (map[uuid.UUID]fleet.CascadeCapability, error) {
	a.healthCalls++
	if a.healthDeadline == a.healthCalls {
		return nil, context.DeadlineExceeded
	}
	facts, err := a.greProofFixture.GRECascadeCapabilities(ctx, nodes)
	return facts, err
}

func (a *greInitialRetryAgents) EntryRosterEpoch(_ context.Context, node uuid.UUID) (string, bool, error) {
	return "", a.owned == node, nil
}

func assertGRERefusalStopsReplays(t *testing.T, w *Writer, agents *greInitialRetryAgents, link uuid.UUID) {
	t.Helper()
	restarted := NewWriter(w.db, WriterDependencies{})
	before, sent := agents.trafficCommands, len(agents.calls)
	for range 3 {
		progress, err := restarted.RunGRELinkWithProof(t.Context(), agents, link)
		if err != nil || progress.Ready || progress.Phase != wire.GRERemoved {
			t.Fatalf("refused attempt did not stay removed: %v", err)
		}
	}
	if agents.trafficCommands != before || len(agents.calls[sent:]) != 2 ||
		agents.calls[sent].Command != wire.GRERemove || agents.calls[sent+1].Command != wire.GRERemove {
		t.Fatal("sweeps retried a refused traffic command or failed to remove both ends")
	}
	assertGREInitialRetryTerminal(t, restarted, link)
}

func (a *greInitialRetryAgents) AdmitGREProof(ctx context.Context, node uuid.UUID, bundle wire.GREProofBundle, deadline time.Time) error {
	if a.failProof && node == a.failNode && len(bundle.Peers) != 0 {
		return a.failure
	}
	if err := a.greProofFixture.AdmitGREProof(ctx, node, bundle, deadline); err != nil {
		return err
	}
	return nil
}

func (a *greInitialRetryAgents) SendGRECommand(ctx context.Context, node uuid.UUID, cmd wire.GRECommand, deadline time.Time) (wire.GREACK, error) {
	if cmd.Command != wire.GRERemove {
		a.trafficCommands++
	}
	if a.failure != nil && a.failNode == node && a.failPhase == cmd.Command {
		return wire.GREACK{}, a.failure
	}
	ack, err := a.fakeGREAgents.SendGRECommand(ctx, node, cmd, deadline)
	if err == nil && a.changeAfter == cmd.Command && node == a.failNode {
		a.agents[node].generation = uuid.New()
	}
	return ack, err
}
