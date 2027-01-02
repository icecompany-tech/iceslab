package parity_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/google/uuid"
	fleet "github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/contract"
	ng "github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/nativegre"
	wire "github.com/icecompany-tech/iceslab/packages/contract"
)

// Inventory and GRE probes are synthetic. Commands use both registered
// mTLS endpoints, including the first ambiguous entry withdrawal.
type abRouteAgent struct {
	*peerRouteAgent
	transport  fleet.NativeGRETransport
	firstExit  ng.Fence
	root       string
	first      ng.Fence
	entryCalls []ng.Fence
	original   []ng.PrepareRequest
	resumed    []ng.PrepareRequest
	interrupt  bool
	recovered  bool
	reports    []uuid.UUID
}

func (a *abRouteAgent) ReadInventory(ctx context.Context, id uuid.UUID) (wire.NativeGREInventory, error) {
	if !a.recovered {
		return a.peerRouteAgent.ReadInventory(ctx, id)
	}
	s, err := a.transport.ReadInventory(ctx, id)
	if err != nil || s.NativeGREv1 || len(s.Managed) != 0 || len(s.Retained) != 1 || len(a.reports) >= 2 {
		return wire.NativeGREInventory{}, ng.ErrReceipt
	}
	f := a.resumed[1-len(a.reports)].Fence
	c := s.Retained[0]
	if f.NodeID != id || s.NodeID != id || f.Generation != s.Generation || c.LinkID != f.LinkID ||
		c.AttemptID != f.AttemptID || c.PlanSHA256 != f.PlanSHA256 || c.Revision != f.Revision {
		return wire.NativeGREInventory{}, ng.ErrReceipt
	}
	a.reports = append(a.reports, id)
	return s, nil
}

func (a *abRouteAgent) Prepare(ctx context.Context, r ng.PrepareRequest) (ng.Fence, error) {
	name := map[string]string{"1": "ab-before", "2": "ab-resumed"}[r.Plan.Revision]
	if a.interrupt && r.Plan.Revision == "2" {
		name = "ab-interrupted"
	} else if os.Getenv(abInterruptEnv) == "1" && r.Plan.Revision == "3" {
		name = "ab-resumed"
	}
	if name == "" {
		return ng.Fence{}, ng.ErrReceipt
	}
	// Feed the lab's synthetic admission view independently of HTTP. This
	// file cannot install, open or withdraw the kernel permit.
	suffix := ".listening"
	if r.Fence.Side == ng.Exit {
		suffix = ".exit.listening"
		data, err := json.Marshal(r.Plan)
		if err != nil {
			return ng.Fence{}, err
		}
		for _, p := range []struct {
			suffix string
			body   []byte
		}{{".plan", data}, {".ready", nil}} {
			out, err := os.OpenFile(filepath.Join(a.root, name+p.suffix), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
			if err != nil {
				return ng.Fence{}, err
			}
			_, err = out.Write(p.body)
			if closeErr := out.Close(); err != nil || closeErr != nil {
				return ng.Fence{}, ng.ErrReceipt
			}
		}
	}
	timer := time.NewTicker(20 * time.Millisecond)
	defer timer.Stop()
	timeout, stop := context.WithTimeout(ctx, 10*time.Second)
	defer stop()
	for {
		st, err := os.Lstat(filepath.Join(a.root, name+suffix))
		if err == nil && st.Mode() == 0600 && st.Size() == 0 {
			break
		}
		if !os.IsNotExist(err) {
			return ng.Fence{}, ng.ErrReceipt
		}
		select {
		case <-timer.C:
		case <-timeout.Done():
			return ng.Fence{}, timeout.Err()
		}
	}
	ack, err := a.transport.Prepare(ctx, r)
	if err != nil || ack != r.Fence {
		return ng.Fence{}, ng.ErrReceipt
	}
	if r.Fence.Revision == "2" || r.Fence.Revision == "3" {
		a.resumed = append(a.resumed, r)
	}
	if r.Fence.Revision == "1" {
		a.original = append(a.original, r)
		if r.Fence.Side == ng.Exit {
			a.firstExit = r.Fence
		} else {
			a.first = r.Fence
		}
	}
	// The real Prepare ACK transfers this exact closed reservation to the
	// successor. Do not carry the old claim into the simulated new roster.
	if r.Fence.Revision == "3" && os.Getenv("ICESLAB_E4_AWG_AB_BUSY") == "1" {
		view := a.inventory[r.Fence.NodeID]
		if len(view.Retained) != 1 || view.Retained[0].LinkID != r.Fence.LinkID || view.Retained[0].Revision != "2" {
			return ng.Fence{}, ng.ErrReceipt
		}
		view.Retained = nil
		a.inventory[r.Fence.NodeID] = view
	}
	return a.peerRouteAgent.Prepare(ctx, r)
}

func (a *abRouteAgent) Probe(ctx context.Context, f ng.Fence) (wire.NativeGREACK, error) {
	return a.transport.Probe(ctx, f)
}

func (a *abRouteAgent) Commit(ctx context.Context, r ng.CommitRequest) (ng.Fence, error) {
	ack, err := a.transport.Commit(ctx, r)
	if err != nil || ack != r.Fence {
		return ng.Fence{}, ng.ErrReceipt
	}
	return a.peerRouteAgent.Commit(ctx, r)
}

func (a *abRouteAgent) Revoke(ctx context.Context, f ng.Fence) (ng.Fence, error) {
	if f.Side == ng.Entry {
		a.entryCalls = append(a.entryCalls, f)
	} else {
		// Fail immediately if the coordinator ever calls Exit before Entry,
		// or if it retries the already confirmed Exit during recovery.
		n := len(a.entryCalls)
		if n == 0 || n > 2 || (n == 1 && len(a.revoked) != 0) || (n == 2 && len(a.revoked) != 2) {
			return ng.Fence{}, ng.ErrReceipt
		}
		entry := a.entryCalls[n-1]
		if entry.Side != ng.Entry || f.Side != ng.Exit || entry.LinkID != f.LinkID || entry.AttemptID != f.AttemptID ||
			entry.Revision != f.Revision || entry.PlanSHA256 != f.PlanSHA256 || !entry.ValidUntil.Equal(f.ValidUntil) {
			return ng.Fence{}, ng.ErrReceipt
		}
		file := filepath.Join(a.root, "ab-closed-"+entry.Revision)
		st, err := os.Lstat(file)
		if err != nil || st.Mode() != 0600 || st.Size() != 64 {
			return ng.Fence{}, ng.ErrReceipt
		}
		digest, err := os.ReadFile(file)
		if err != nil || string(digest) != entry.PlanSHA256 {
			return ng.Fence{}, ng.ErrReceipt
		}
	}
	ack, err := a.transport.Revoke(ctx, f)
	if err != nil {
		return ng.Fence{}, err
	}
	if ack != f {
		return ng.Fence{}, ng.ErrReceipt
	}
	return a.peerRouteAgent.Revoke(ctx, f)
}

func (a *abRouteAgent) observeEntryRecovery(t *testing.T, installed ng.Result) {
	t.Helper()
	f := a.first
	if f.LinkID != installed.LinkID || f.AttemptID != installed.AttemptID || f.PlanSHA256 != installed.PlanSHA256 || f.Revision != installed.Revision ||
		!f.ValidUntil.Equal(installed.ValidUntil) || f.Side != ng.Entry || len(a.active) != 1 || len(a.revoked) != 1 || a.revoked[0].Side != ng.Exit {
		t.Fatal("unexpected recovery scope")
	}
	a.inventory[f.NodeID] = *greFixtureTransition(a.inventory[f.NodeID], a.plans[f.LinkID], f, wire.NativeGRERevokePath)
	delete(a.active, f.LinkID)
}

func (a *abRouteAgent) checkRevocations(t *testing.T) {
	t.Helper()
	// The first failed response and its registered recovery never enter
	// the inventory wrapper's list of confirmed calls.
	if len(a.entryCalls) != 2 || len(a.revoked) != 3 || a.entryCalls[0] != a.first || a.revoked[1] != a.entryCalls[1] {
		t.Fatal("wrong confirmed route withdrawal count")
	}
	for i, exit := range []ng.Fence{a.revoked[0], a.revoked[2]} {
		entry := a.entryCalls[i]
		plan := a.plans[entry.LinkID]
		if entry.Side != ng.Entry || exit.Side != ng.Exit || exit.NodeID != plan.Exit.NodeID || exit.Generation != plan.Exit.Generation ||
			exit.LinkID != entry.LinkID || exit.Revision != entry.Revision || exit.PlanSHA256 != entry.PlanSHA256 ||
			exit.AttemptID != entry.AttemptID || !exit.ValidUntil.Equal(entry.ValidUntil) {
			t.Fatal("missing exact exit withdrawal")
		}
	}
}

func checkABRouteJournal(t *testing.T, f productAccessOperator, got ng.Result, want ng.Status, entry, exit bool) {
	t.Helper()
	var ok bool
	err := f.pool.QueryRow(f.ctx, `SELECT status=$2 AND entry_revoked=$3 AND exit_revoked=$4 AND
 revision::text=$5 AND plan_sha256=$6 AND plan->>'attemptId'=$7
 FROM panel.native_gre_journal WHERE link_id=$1`, got.LinkID, string(want), entry, exit, got.Revision, got.PlanSHA256, got.AttemptID.String()).Scan(&ok)
	if err != nil || !ok {
		t.Fatalf("unexpected entry journal, want %s", want)
	}
}
