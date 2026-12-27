package nativegre

import (
	"context"
	"errors"
	"net/netip"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	wire "github.com/icecompany-tech/iceslab/packages/contract"
)

type testStore struct {
	sync.Mutex
	testJournal
}

func (s *testStore) WithLink(ctx context.Context, _ uuid.UUID, run func(Journal) error) error {
	s.Lock()
	defer s.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	return run(&s.testJournal)
}

type testJournal struct {
	record Record
	fail   func(Record) error
}

func (j *testJournal) Load(context.Context) (Record, bool, error) {
	return j.record, j.record.Status != "", nil
}

func (j *testJournal) Reserve(ctx context.Context, r Record, _ Admission, _ func() time.Time) error {
	return j.Save(ctx, r)
}

func (j *testJournal) Save(ctx context.Context, r Record) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if j.fail != nil {
		if err := j.fail(r); err != nil {
			return err
		}
	}
	j.record = r
	return nil
}

type testTransport struct {
	t        *testing.T
	calls    []string
	prepared map[Fence]bool
	active   map[Fence]bool
	revoked  map[Fence]bool
	probe    func(Fence) wire.NativeGREACK
	hook     func(string) error
}

func (s *testTransport) call(ctx context.Context, method string, f Fence) error {
	s.t.Helper()
	if err := ctx.Err(); err != nil {
		s.t.Fatalf("agent called with canceled context: %s %s", method, f.Side)
	}
	call := method + " " + string(f.Side)
	s.calls = append(s.calls, call)
	if s.hook != nil {
		return s.hook(call)
	}
	return nil
}

func (s *testTransport) Prepare(ctx context.Context, request PrepareRequest) (Fence, error) {
	f := request.Fence
	digest, err := request.Plan.Digest()
	if err != nil || digest != f.PlanSHA256 || request.Plan.Revision != f.Revision || !request.Plan.ValidUntil.Equal(f.ValidUntil) {
		s.t.Fatal("prepare payload lost its fence")
	}
	if s.revoked[f] {
		s.t.Fatal("revoked prepare replayed")
	}
	s.prepared[f] = true
	return f, s.call(ctx, "prepare", f)
}

func (s *testTransport) Probe(ctx context.Context, f Fence) (wire.NativeGREACK, error) {
	if !s.prepared[f] || s.active[f] {
		s.t.Fatal("probe ran outside the staged phase")
	}
	return s.probe(f), s.call(ctx, "probe", f)
}

func (s *testTransport) Commit(ctx context.Context, request CommitRequest) (Fence, error) {
	f := request.Fence
	if !s.prepared[f] || s.revoked[f] || request.EntryProbe.PlanSHA256 != f.PlanSHA256 ||
		request.ExitProbe.PlanSHA256 != f.PlanSHA256 || request.EntryProbe.NodeID == request.ExitProbe.NodeID {
		s.t.Fatal("commit reached an agent without both stage proofs")
	}
	switch f.Side {
	case Entry:
		if request.ExitCommitted == nil || !s.active[*request.ExitCommitted] || request.ExitCommitted.Side != Exit ||
			request.ExitCommitted.Revision != f.Revision || request.ExitCommitted.PlanSHA256 != f.PlanSHA256 {
			s.t.Fatal("entry commit reached the agent without the exit commit receipt")
		}
	case Exit:
		if request.ExitCommitted != nil {
			s.t.Fatal("exit commit supplied a previous receipt")
		}
	}
	s.active[f] = true
	return f, s.call(ctx, "commit", f)
}

func (s *testTransport) Revoke(ctx context.Context, f Fence) (Fence, error) {
	if err := s.call(ctx, "revoke", f); err != nil {
		return Fence{}, err
	}
	delete(s.prepared, f)
	delete(s.active, f)
	s.revoked[f] = true
	return f, nil
}

type fixture struct {
	c         *Coordinator
	s         *testStore
	transport *testTransport
	plan      wire.NativeGREPlan
	admission Admission
	now       time.Time
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	id := func(n byte) uuid.UUID { return uuid.UUID{15: n} }
	f := &fixture{s: &testStore{}, now: time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)}
	entry := wire.NativeGREPairSide{NodeID: id(1), Outer: netip.MustParseAddr("192.0.2.10")}
	exit := wire.NativeGREPairSide{NodeID: id(2), Outer: netip.MustParseAddr("192.0.2.20")}
	source, snat := netip.MustParsePrefix("10.51.0.10/32"), netip.MustParseAddr("198.51.100.20")
	f.plan = wire.NativeGREPlan{
		PairID: id(3), LinkID: id(4), AttemptID: id(5), Revision: "1",
		Entry: wire.NativeGREEnd{NativeGREPairSide: entry, Generation: id(6), Inner: netip.MustParsePrefix("10.80.0.0/31")},
		Exit:  wire.NativeGREEnd{NativeGREPairSide: exit, Generation: id(7), Inner: netip.MustParsePrefix("10.80.0.1/31")},
		Key:   7, MTU: 1400, IssuedAt: f.now, ValidUntil: f.now.Add(wire.NativeGRELifetime),
		Policies: []wire.NativeGREPolicy{
			{Source: source, SNAT: snat, EntryTable: 1001, EntryPriority: 2001, ExitTable: 1001, ExitPriority: 2001},
		},
	}
	f.admission = Admission{
		Pair: wire.NativeGREPair{ID: f.plan.PairID, Approved: true, Entry: entry, Exit: exit},
		Resources: []wire.NativeGRELocalResources{
			{NodeID: entry.NodeID},
			{NodeID: exit.NodeID, AssignedSNAT: []netip.Addr{snat}},
		},
		Entry: wire.NativeGREAgent{NodeID: entry.NodeID, Generation: f.plan.Entry.Generation, NativeGREv1: true},
		Exit:  wire.NativeGREAgent{NodeID: exit.NodeID, Generation: f.plan.Exit.Generation, NativeGREv1: true},
	}
	f.transport = &testTransport{
		t: t, prepared: make(map[Fence]bool), active: make(map[Fence]bool), revoked: make(map[Fence]bool),
		probe: func(fence Fence) wire.NativeGREACK {
			return wire.NativeGREACK{
				NodeID: fence.NodeID, Generation: fence.Generation, PlanSHA256: fence.PlanSHA256,
				Revision: fence.Revision, ObservedAt: f.now, OuterMTU: 1500, KernelGRE: true,
				PeerRoute: true, Protocol47: true, ReturnPath: true, PMTUAndMSS: true,
				Egress: []wire.NativeGREEgressACK{{Source: source, SNAT: snat, TCP: true, UDP: true, ICMP: true}},
			}
		},
	}
	f.c = f.newCoordinator()
	return f
}

func (f *fixture) newCoordinator() *Coordinator {
	return New(f.s, f.transport, f.inspect, func() time.Time { return f.now })
}

func (f *fixture) inspect(_ context.Context, plan wire.NativeGREPlan) (Admission, error) {
	return f.transport.observe(f.admission, plan, f.now)
}

func (s *testTransport) observe(a Admission, p wire.NativeGREPlan, now time.Time) (Admission, error) {
	digest, err := p.Digest()
	if err != nil {
		return Admission{}, err
	}
	r := Record{Plan: p, PlanSHA256: digest}
	var snapshots [2]wire.NativeGREInventory
	for i, side := range [2]Side{Entry, Exit} {
		fence := r.fence(side)
		snapshot := wire.NativeGREInventory{
			Schema: wire.NativeGREInventorySchema, NodeID: fence.NodeID, Generation: fence.Generation,
			Revision: "1", ObservedAt: now, NativeGREv1: true, Resources: emptyTestResources(fence.NodeID),
		}
		if side == Exit {
			snapshot.Resources.AssignedSNAT = a.Resources[1].AssignedSNAT
		}
		if s.active[fence] {
			snapshot.Managed = []wire.NativeGREManagedClaim{r.liveTestClaim(side)}
		}
		snapshots[i] = snapshot
	}
	a.snapshots = &snapshots
	return a, nil
}

func emptyTestResources(id uuid.UUID) wire.NativeGRELocalResources {
	return wire.NativeGRELocalResources{
		NodeID: id, Tunnels: []wire.NativeGRETunnelClaim{}, Addresses: []netip.Addr{},
		Routes: []netip.Prefix{}, Tables: []uint32{}, Priorities: []uint32{},
		SNAT: []netip.Addr{}, AssignedSNAT: []netip.Addr{},
	}
}

func (r Record) liveTestClaim(side Side) wire.NativeGREManagedClaim {
	fence := r.fence(side)
	until := r.Plan.ValidUntil.Truncate(time.Second).UTC()
	end, peer := r.Plan.Entry, r.Plan.Exit
	if side == Exit {
		end, peer = peer, end
	}
	resources := emptyTestResources(end.NodeID)
	resources.Addresses = []netip.Addr{end.Inner.Addr()}
	resources.Tunnels = []wire.NativeGRETunnelClaim{{LocalOuter: end.Outer, RemoteOuter: peer.Outer, Key: r.Plan.Key}}
	resources.Routes = []netip.Prefix{netip.PrefixFrom(end.Inner.Addr(), 32)}
	for _, rule := range r.Plan.Policies {
		table, priority := rule.EntryTable, rule.EntryPriority
		if side == Exit {
			table, priority = rule.ExitTable, rule.ExitPriority
			resources.Routes = append(resources.Routes, rule.Source)
			resources.SNAT = append(resources.SNAT, rule.SNAT)
		}
		resources.Tables = append(resources.Tables, table)
		resources.Priorities = append(resources.Priorities, priority)
	}
	return wire.NativeGREManagedClaim{
		LinkID: fence.LinkID, AttemptID: fence.AttemptID, Revision: fence.Revision,
		PlanSHA256: fence.PlanSHA256, Resources: resources, ActiveUntil: &until,
	}
}

func assertCalls(t *testing.T, f *fixture, want ...string) {
	t.Helper()
	if !reflect.DeepEqual(f.transport.calls, want) {
		t.Fatalf("calls = %v, want %v", f.transport.calls, want)
	}
}

func TestNativeGREApplyOrderAndReplay(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()
	first, err := f.c.Apply(ctx, f.plan)
	if err != nil || !first.ValidUntil.Equal(f.plan.ValidUntil) || f.s.record.Status != Active || len(f.transport.active) != 2 {
		t.Fatalf("apply: result=%+v, status=%s, err=%v", first, f.s.record.Status, err)
	}
	f.now = f.now.Add(time.Second)
	replay, err := f.newCoordinator().Apply(ctx, f.plan)
	if err != nil || replay != first {
		t.Fatalf("replay: %+v, err=%v", replay, err)
	}
	changed := f.plan
	changed.ValidUntil = changed.ValidUntil.Add(-time.Second)
	if _, err := f.c.Apply(ctx, changed); !errors.Is(err, ErrStaleRevision) {
		t.Fatalf("changed plan reused the revision: %v", err)
	}
	assertCalls(t, f, "prepare exit", "prepare entry", "probe exit", "probe entry", "commit exit", "commit entry")
}

func TestNativeGRERejectsAdmissionBeforePrepare(t *testing.T) {
	for _, change := range []struct {
		name string
		edit func(*fixture)
		want error
	}{
		{"unapproved pair", func(f *fixture) { f.admission.Pair.Approved = false }, wire.ErrNativeGREInvalid},
		{"unsupported agent", func(f *fixture) { f.admission.Exit.NativeGREv1 = false }, wire.ErrNativeGREUnready},
		{"changed generation", func(f *fixture) { f.admission.Entry.Generation = uuid.UUID{15: 20} }, wire.ErrNativeGREUnready},
		{"route conflict", func(f *fixture) { f.admission.Resources[0].Routes = []netip.Prefix{f.plan.Policies[0].Source} }, wire.ErrNativeGREConflict},
	} {
		t.Run(change.name, func(t *testing.T) {
			f := newFixture(t)
			change.edit(f)
			if _, err := f.c.Apply(t.Context(), f.plan); !errors.Is(err, change.want) {
				t.Fatalf("apply: got %v, want %v", err, change.want)
			}
			assertCalls(t, f)
			if f.s.record.Status != "" {
				t.Fatal("validation failure consumed the revision")
			}
		})
	}
}

func TestNativeGREClosesBothOnFailureAndOnCanceledCommit(t *testing.T) {
	for _, tc := range []struct {
		failAt string
		calls  []string
	}{
		{"prepare exit", []string{"prepare exit", "revoke entry", "revoke exit"}},
		{"prepare entry", []string{"prepare exit", "prepare entry", "revoke entry", "revoke exit"}},
		{"probe entry", []string{"prepare exit", "prepare entry", "probe exit", "probe entry", "revoke entry", "revoke exit"}},
		{"commit exit", []string{"prepare exit", "prepare entry", "probe exit", "probe entry", "commit exit", "revoke entry", "revoke exit"}},
		{"commit entry", []string{"prepare exit", "prepare entry", "probe exit", "probe entry", "commit exit", "commit entry", "revoke entry", "revoke exit"}},
	} {
		t.Run(tc.failAt, func(t *testing.T) {
			f := newFixture(t)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			disconnected := errors.New("reply lost after applying")
			f.transport.hook = func(call string) error {
				if call == tc.failAt {
					cancel()
					return disconnected
				}
				return nil
			}
			result, err := f.c.Apply(ctx, f.plan)
			if result != (Result{}) || !errors.Is(err, disconnected) || f.s.record.Status != Revoked ||
				len(f.transport.active) != 0 || len(f.transport.prepared) != 0 {
				t.Fatalf("apply result=%+v, status=%s, err=%v", result, f.s.record.Status, err)
			}
			if _, err := f.newCoordinator().Apply(t.Context(), f.plan); !errors.Is(err, ErrWithdrawn) {
				t.Fatalf("withdrawn attempt replay: %v", err)
			}
			assertCalls(t, f, tc.calls...)
		})
	}
}

func TestNativeGREProbeMismatchNeverCommits(t *testing.T) {
	f := newFixture(t)
	probe := f.transport.probe
	f.transport.probe = func(fence Fence) wire.NativeGREACK {
		ack := probe(fence)
		if fence.Side == Entry {
			ack.Egress[0].TCP = false
		}
		return ack
	}
	if _, err := f.c.Apply(t.Context(), f.plan); !errors.Is(err, wire.ErrNativeGREUnready) {
		t.Fatalf("apply: %v", err)
	}
	assertCalls(t, f, "prepare exit", "prepare entry", "probe exit", "probe entry", "revoke entry", "revoke exit")
}

func TestNativeGRERevokeResumesOnlyMissingEndEvenAfterExpiry(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()
	if _, err := f.c.Apply(ctx, f.plan); err != nil {
		t.Fatal(err)
	}
	f.transport.calls = nil
	lost := errors.New("entry unreachable")
	f.transport.hook = func(call string) error {
		if call == "revoke entry" {
			return lost
		}
		return nil
	}
	if err := f.c.Revoke(ctx, f.plan.LinkID, "1"); !errors.Is(err, lost) || f.s.record.Status != Revoking ||
		!f.s.record.ExitRevoked || f.s.record.EntryRevoked {
		t.Fatalf("partial revoke: status=%s err=%v", f.s.record.Status, err)
	}
	f.now = f.plan.ValidUntil.Add(time.Minute)
	f.transport.hook = nil
	resumed := f.newCoordinator()
	if err := resumed.Revoke(ctx, f.plan.LinkID, "1"); err != nil || f.s.record.Status != Revoked || len(f.transport.active) != 0 {
		t.Fatalf("resume revoke: status=%s err=%v", f.s.record.Status, err)
	}
	if err := resumed.Revoke(ctx, f.plan.LinkID, "1"); err != nil {
		t.Fatal(err)
	}
	assertCalls(t, f, "revoke entry", "revoke exit", "revoke entry")
}

func TestNativeGREExpiredOrChangedDuringCommitNeverReportsActive(t *testing.T) {
	for _, tc := range []struct {
		name, at string
		edit     func(*fixture)
	}{
		{"expires before entry commit", "commit exit", func(f *fixture) { f.now = f.plan.ValidUntil }},
		{"generation changes after entry commits", "commit entry", func(f *fixture) { f.admission.Exit.Generation = uuid.UUID{15: 20} }},
		{"approval withdrawn before entry commit", "commit exit", func(f *fixture) { f.admission.Pair.Approved = false }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t)
			f.transport.hook = func(call string) error {
				if call == tc.at {
					tc.edit(f)
				}
				return nil
			}
			if result, err := f.c.Apply(t.Context(), f.plan); result != (Result{}) || err == nil ||
				f.s.record.Status != Revoked || len(f.transport.active) != 0 {
				t.Fatalf("apply: %+v status=%s err=%v", result, f.s.record.Status, err)
			}
			if tc.at == "commit exit" {
				assertCalls(t, f, "prepare exit", "prepare entry", "probe exit", "probe entry", "commit exit", "revoke entry", "revoke exit")
			}
		})
	}
}

func TestNativeGREJournalRecoveryAndRevisionFence(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()
	digest, err := f.plan.Digest()
	if err != nil {
		t.Fatal(err)
	}
	f.s.record = Record{Status: Applying, Plan: f.plan, PlanSHA256: digest}
	if _, err := f.c.Apply(ctx, f.plan); !errors.Is(err, ErrWithdrawn) || f.s.record.Status != Revoked {
		t.Fatalf("ambiguous restart: %s, %v", f.s.record.Status, err)
	}
	newer := f.plan
	newer.Revision = "2"
	newer.AttemptID = uuid.UUID{15: 21}
	if _, err := f.c.Apply(ctx, newer); err != nil || f.s.record.Status != Active {
		t.Fatalf("apply after cleanup: %s, %v", f.s.record.Status, err)
	}
	if err := f.c.Revoke(ctx, newer.LinkID, "1"); !errors.Is(err, ErrStaleRevision) {
		t.Fatalf("stale revoke: %v", err)
	}
	if _, err := f.c.Apply(ctx, f.plan); !errors.Is(err, ErrStaleRevision) {
		t.Fatalf("stale apply: %v", err)
	}
	assertCalls(t, f, "revoke entry", "revoke exit", "prepare exit", "prepare entry", "probe exit", "probe entry", "commit exit", "commit entry")
}

func TestNativeGREJournalFailureAfterCommitClosesBoth(t *testing.T) {
	f := newFixture(t)
	journalFailed := errors.New("journal write failed")
	f.s.fail = func(r Record) error {
		if r.Status == Active {
			return journalFailed
		}
		return nil
	}
	if _, err := f.c.Apply(t.Context(), f.plan); !errors.Is(err, journalFailed) || f.s.record.Status != Revoked ||
		len(f.transport.active) != 0 {
		t.Fatalf("activation survived journal failure: %v", err)
	}
	assertCalls(t, f, "prepare exit", "prepare entry", "probe exit", "probe entry", "commit exit", "commit entry", "revoke entry", "revoke exit")
}

func TestNativeGREConcurrentReplayCommitsOnce(t *testing.T) {
	f := newFixture(t)
	type outcome struct {
		result Result
		err    error
	}
	start := make(chan struct{})
	done := make(chan outcome, 2)
	for range 2 {
		go func() {
			<-start
			result, err := f.newCoordinator().Apply(t.Context(), f.plan)
			done <- outcome{result, err}
		}()
	}
	close(start)
	first, second := <-done, <-done
	if first.err != nil || second.err != nil || first.result != second.result {
		t.Fatalf("concurrent replay: %v, %v", first, second)
	}
	assertCalls(t, f, "prepare exit", "prepare entry", "probe exit", "probe entry", "commit exit", "commit entry")
}

func TestNativeGREReceiptMustMatchExactFence(t *testing.T) {
	expected := Fence{Side: Exit, Revision: "4", Generation: uuid.UUID{15: 4}, ValidUntil: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)}
	got := expected
	got.Generation = uuid.UUID{15: 5}
	if err := checkReceipt(expected, got, nil); !errors.Is(err, ErrReceipt) {
		t.Fatalf("wrong generation receipt: %v", err)
	}
	got = expected
	got.ValidUntil = got.ValidUntil.Add(time.Nanosecond)
	if err := checkReceipt(expected, got, nil); !errors.Is(err, ErrReceipt) {
		t.Fatalf("extended deadline receipt: %v", err)
	}
}

func TestNativeGRERechecksAdmissionAfterActiveJournalWrite(t *testing.T) {
	for _, tc := range []struct {
		name string
		edit func(*fixture)
		want error
	}{
		{"approval removed", func(f *fixture) { f.admission.Pair.Approved = false }, wire.ErrNativeGREInvalid},
		{"agent restarted", func(f *fixture) { f.admission.Exit.Generation = uuid.UUID{15: 89} }, wire.ErrNativeGREUnready},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t)
			saving := make(chan struct{})
			resume := make(chan struct{})
			f.s.fail = func(r Record) error {
				if r.Status == Active {
					close(saving)
					<-resume
				}
				return nil
			}
			type outcome struct {
				result Result
				err    error
			}
			result := make(chan outcome, 1)
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			defer cancel()
			go func() {
				r, err := f.c.Apply(ctx, f.plan)
				result <- outcome{r, err}
			}()
			select {
			case <-saving:
				tc.edit(f)
				close(resume)
			case <-ctx.Done():
				close(resume)
				t.Fatal("did not reach active journal write")
			}
			got := <-result
			if got.result != (Result{}) || !errors.Is(got.err, tc.want) ||
				f.s.record.Status != Revoked || len(f.transport.active) != 0 {
				t.Fatalf("published a withdrawn plan: %+v, status=%s", got, f.s.record.Status)
			}
			assertCalls(t, f, "prepare exit", "prepare entry", "probe exit", "probe entry", "commit exit", "commit entry", "revoke entry", "revoke exit")
		})
	}
}

func TestNativeGREApplyWithoutInspectorIsClosed(t *testing.T) {
	f := newFixture(t)
	c := New(f.s, f.transport, nil, func() time.Time { return f.now })
	if got, err := c.Apply(t.Context(), f.plan); got != (Result{}) || !errors.Is(err, wire.ErrNativeGREUnready) {
		t.Fatalf("apply without independent inspector: %+v %v", got, err)
	}
	assertCalls(t, f)
	if f.s.record.Status != "" {
		t.Fatal("missing inspector created a journal record")
	}
}
