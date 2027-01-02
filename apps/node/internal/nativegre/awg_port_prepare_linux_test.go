package nativegre

import (
	"context"
	"errors"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"syscall"
	"testing"
	"time"

	"github.com/icecompany-tech/iceslab/apps/node/internal/awgports"
)

const awgPortFixtureIndex = 92

type awgPortFixtureOptions struct {
	at                            time.Time
	phase                         Phase
	withoutRouteACK, withoutProbe bool
	probeIndex                    int
}

type awgPortPrepareFixture struct {
	runtime     *RecoveredExecutor
	routes      *LinuxRPDB
	kernel      *rpdbFake
	fence       *LinuxNFTFence
	nft         *nftFake
	drawing     Drawing
	reservation awgports.Reservation
	record      Record
}

func portInstallFixture(at time.Time) fixture {
	template := testFixture()
	template.plan.Policies = template.plan.Policies[1:]
	if !at.IsZero() {
		template.now, template.plan.IssuedAt, template.plan.ValidUntil = at, at, at.Add(30*time.Second)
		template.entry.ObservedAt, template.exit.ObservedAt = at, at
	}
	return template
}

func newAWGPortPrepareFixture(t *testing.T, opts awgPortFixtureOptions) *awgPortPrepareFixture {
	t.Helper()
	return newAWGPortObservationFixture(t, opts, portInstallFixture(opts.at), false)
}
func newAWGPortObservationFixture(t *testing.T, opts awgPortFixtureOptions, template fixture, isolated bool) *awgPortPrepareFixture {
	t.Helper()
	drawing, err := Compile(template.plan, template.pair, template.exit, template.entry.Claims, template.now)
	if err != nil {
		t.Fatal(err)
	}
	routes, kernel, _ := rpdbForPlan(t, drawing.Netlink, testID(51))
	// Even if a regression reaches the real uplink reader, its namespace
	// guard must reject this synthetic inode before opening a route socket.
	ns, err := os.Stat("/proc/thread-self/ns/net")
	if err != nil {
		t.Fatal(err)
	}
	if stat, ok := ns.Sys().(*syscall.Stat_t); !ok || (stat.Ino == routes.local.Namespace) != isolated {
		t.Fatal("unexpected fixture namespace")
	}
	fence, nft, _, _ := nftFixture(t, ExitSide)
	fence.id = routes.id
	fence.local = routes.local
	fence.now = func() time.Time { return template.now }
	fence.link = func(_ context.Context, owner Owner, tunnel Tunnel) (int, error) {
		if owner != drawing.Netlink.Owner || tunnel != drawing.Netlink.Tunnel {
			return 0, ErrNativeGREConflict
		}
		return awgPortFixtureIndex, nil
	}
	nft.target = fence.tableName(drawing.Netlink.Owner.LinkID)
	path := initializeTestJournal(t, routes.id)
	journal, err := lockFileJournal(path, routes.id)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(journal.release)
	if _, err := journal.read(); err != nil {
		t.Fatal(err)
	}

	// NewExecutor and all journal transitions are real. Its RPDB driver and
	// nft reader are synthetic, and the link mutation backend cannot open.
	links := &LinuxGRELink{local: routes.local, id: routes.id}
	executor, err := NewExecutor(routes.local, &LinuxNetlink{links: links, routes: routes}, fence, journal)
	if err != nil {
		t.Fatal(err)
	}
	executor.now = fence.now
	f := &awgPortPrepareFixture{runtime: &RecoveredExecutor{Executor: executor, journal: journal, fence: fence},
		routes: routes, kernel: kernel, fence: fence, nft: nft, drawing: drawing}
	packet := drawing.Fence.Policies[0]
	f.reservation = awgports.Reservation{
		Ref: awgports.ReservationRef{ID: testID(81), Version: 2}, DeviceID: testID(82), LeaseID: testID(83),
		LeaseVersion: 4, LeaseUntil: template.now.Add(time.Minute), LocalIP: packet.SNAT, PeerIP: packet.Source.Addr(),
		Transport: "udp", First: 31001, Last: 31001, PeerFirst: 41001,
	}
	if err := routes.PrepareOwnedRoutes(t.Context(), drawing.Netlink, awgPortFixtureIndex); err != nil {
		t.Fatalf("stage synthetic routes: %v", err)
	}
	routeACK, err := routes.RouteReceipt(drawing.Netlink)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := encodeProjection(drawing.Netlink)
	if err != nil {
		t.Fatal(err)
	}
	if opts.withoutRouteACK {
		routeACK = ""
	}
	record := Record{Owner: drawing.Netlink.Owner, ValidUntil: drawing.Fence.ValidUntil, Projection: raw}
	for _, phase := range []Phase{Preparing, Prepared, Opening, Active} {
		if phase > opts.phase {
			break
		}
		record.Phase = phase
		if phase == Prepared {
			record.RouteACK = routeACK
		}
		if phase == Prepared && opts.withoutProbe {
			// Legacy active records retain a probe digest without a witness.
			record.ProbeSHA = [32]byte{1}
		}
		if err := storeInventoryJournalRecord(t.Context(), journal, record); err != nil {
			t.Fatalf("store fixture phase %d: %v", phase, err)
		}
		if phase == Prepared && !opts.withoutProbe {
			index := awgPortFixtureIndex
			if opts.probeIndex != 0 {
				index = opts.probeIndex
			}
			record.ProbeFence = ProbeWitness{TableHandle: 7, InterfaceIndex: index}
			record.ProbeSHA = [32]byte{1}
			if err := storeInventoryJournalRecord(t.Context(), journal, record); err != nil {
				t.Fatalf("store fixture probe witness: %v", err)
			}
		}
		f.record = record
	}
	table := nftFakeTable{cap: nftCapsule{Plan: drawing.Fence, State: nftStaged}, handle: 7, marker: fence.tableMarker()}
	if opts.phase == Active || opts.phase == 0 {
		table.handle = 8
		table.cap.State, table.cap.IfIndex, table.cap.Cutoff = nftOpened, awgPortFixtureIndex, drawing.Fence.ValidUntil.Truncate(time.Second)
		table.lease = true
	}
	nft.tables[nft.target] = table
	fence.receipts = map[Slot]nftSnapshot{drawing.Fence.Owner.Slot: {
		name: nft.target, handle: table.handle, capsule: table.cap, lease: table.lease,
	}}
	return f
}

func (f *awgPortPrepareFixture) changeTable(change func(*nftFakeTable)) {
	table := f.nft.tables[f.nft.target]
	change(&table)
	f.nft.tables[f.nft.target] = table
}

func TestRecoveredExecutorPrepareAWGPortRejectsForeignControl(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*awgPortPrepareFixture, *awgports.ReservationRef)
		want   error
	}{
		{"unconfigured route backend", func(f *awgPortPrepareFixture, _ *awgports.ReservationRef) { f.runtime.Executor.netlink = &fakeKernel{} }, ErrNativeGREUnready},
		{"foreign link generation", func(f *awgPortPrepareFixture, _ *awgports.ReservationRef) {
			f.runtime.Executor.netlink.(*LinuxNetlink).links.local.Generation = testID(91)
		}, ErrNativeGREUnready},
		{"foreign route installation", func(f *awgPortPrepareFixture, _ *awgports.ReservationRef) { f.routes.id.StoreID = testID(91) }, ErrNativeGREUnready},
		{"different fence instance", func(f *awgPortPrepareFixture, _ *awgports.ReservationRef) { f.runtime.Executor.fence = &fakeKernel{} }, ErrNativeGREUnready},
		{"zero reservation identity", func(_ *awgPortPrepareFixture, r *awgports.ReservationRef) { *r = awgports.ReservationRef{} }, awgports.ErrInvalidPortCheck},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newAWGPortPrepareFixture(t, awgPortFixtureOptions{phase: Active})
			ref := f.reservation.Ref
			tc.change(f, &ref)
			deny := func(context.Context, awgports.ReservationRef) (awgports.Reservation, Drawing, error) {
				t.Fatal("untrusted control reached the authority")
				return awgports.Reservation{}, Drawing{}, nil
			}
			if c, err := f.runtime.ClaimAWGPort(t.Context(), ref, deny); c != nil || !errors.Is(err, tc.want) {
				t.Fatal("claim accepted foreign control")
			}
			err := f.runtime.PrepareAWGPort(t.Context(), ref, deny)
			if !errors.Is(err, tc.want) {
				t.Fatalf("prepare returned %v, want %v", err, tc.want)
			}
		})
	}
}

func TestRecoveredExecutorPrepareAWGPortRejectsUnconfirmedExit(t *testing.T) {
	for _, tc := range []struct {
		name            string
		opts            awgPortFixtureOptions
		change          func(*awgPortPrepareFixture)
		want            error
		authorityCalls  int
		diagnosticPhase Phase
	}{
		{name: "zero authority result", opts: awgPortFixtureOptions{phase: Active}, change: func(f *awgPortPrepareFixture) { f.reservation = awgports.Reservation{}; f.drawing = Drawing{} }, want: ErrNativeGREConflict},
		{name: "foreign reservation version", opts: awgPortFixtureOptions{phase: Active}, change: func(f *awgPortPrepareFixture) { f.reservation.Ref.Version++ }, want: ErrNativeGREConflict},
		{name: "entry side", opts: awgPortFixtureOptions{phase: Active}, change: func(f *awgPortPrepareFixture) {
			f.drawing.Fence.Side = EntrySide
			f.drawing.Fence.Owner.Side = EntrySide
			f.drawing.Netlink.Owner.Side = EntrySide
		}, want: ErrNativeGREConflict},
		{name: "foreign owner attempt", opts: awgPortFixtureOptions{phase: Active}, change: func(f *awgPortPrepareFixture) {
			f.drawing.Fence.Owner.AttemptID = testID(92)
			f.drawing.Netlink.Owner.AttemptID = testID(92)
		}, want: ErrNativeGREConflict},
		{name: "foreign peer", opts: awgPortFixtureOptions{phase: Active}, change: func(f *awgPortPrepareFixture) { f.reservation.PeerIP = netip.MustParseAddr("10.77.1.20") }, want: ErrNativeGREConflict},
		{name: "foreign SNAT", opts: awgPortFixtureOptions{phase: Active}, change: func(f *awgPortPrepareFixture) { f.reservation.LocalIP = netip.MustParseAddr("192.0.2.11") }, want: ErrNativeGREConflict},
		{name: "live witness without journal", want: ErrNativeGREUnready},
		{name: "prepared is inventory only", opts: awgPortFixtureOptions{phase: Prepared}, want: ErrNativeGREConflict, diagnosticPhase: Prepared},
		{name: "opening is not active", opts: awgPortFixtureOptions{phase: Opening}, want: ErrNativeGREConflict},
		{name: "active without route ACK", opts: awgPortFixtureOptions{phase: Active, withoutRouteACK: true}, want: ErrNativeGREUnready},
		{name: "active without probe witness", opts: awgPortFixtureOptions{phase: Active, withoutProbe: true}, want: ErrNativeGREUnready, diagnosticPhase: Active},
		{name: "live interface differs from probe witness", opts: awgPortFixtureOptions{phase: Active, probeIndex: 93}, want: ErrNativeGREConflict},
		{name: "active journal without kernel lease", opts: awgPortFixtureOptions{phase: Active}, change: func(f *awgPortPrepareFixture) { f.changeTable(func(table *nftFakeTable) { table.lease = false }) }, want: ErrNativeGREUnready},
		{name: "matching table without open receipt", opts: awgPortFixtureOptions{phase: Active}, change: func(f *awgPortPrepareFixture) { delete(f.fence.receipts, f.record.Owner.Slot) }, want: ErrNativeGREConflict, diagnosticPhase: Active},
		{name: "live fence without owned routes", opts: awgPortFixtureOptions{phase: Active}, change: func(f *awgPortPrepareFixture) { clear(f.kernel.objects) }, want: ErrNativeGREConflict, authorityCalls: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newAWGPortPrepareFixture(t, tc.opts)
			ref, owner := f.reservation.Ref, f.drawing.Fence.Owner
			if tc.change != nil {
				tc.change(f)
			}
			if tc.diagnosticPhase != 0 {
				if err := f.runtime.CheckInventoryOwner(t.Context(), f.routes, f.drawing, tc.diagnosticPhase); err != nil {
					t.Fatalf("inventory should be observable without granting a publication: %v", err)
				}
			}
			path := filepath.Join(f.runtime.journal.path, journalFile)
			before, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			routes, nft, authority := len(f.kernel.writes), len(f.nft.writes), len(f.kernel.authority)
			calls := 0
			resolve := func(_ context.Context, key awgports.ReservationRef) (awgports.Reservation, Drawing, error) {
				calls++
				if key != ref {
					t.Fatal("unexpected authority key")
				}
				return f.reservation, f.drawing, nil
			}
			err = f.runtime.PrepareAWGPort(t.Context(), ref, resolve)
			if !errors.Is(err, tc.want) || calls != 1 {
				t.Fatalf("prepare returned %v after %d authority lookups, want %v after one", err, calls, tc.want)
			}
			if len(f.kernel.writes) != routes || len(f.nft.writes) != nft ||
				!slices.Equal(f.kernel.authority[authority:], slices.Repeat([]RPDBAction{RPDBCheck}, tc.authorityCalls)) {
				t.Fatalf("refusal touched kernel state or read beyond its proof: %v", f.kernel.authority[authority:])
			}
			authority = len(f.kernel.authority)
			if c, err := f.runtime.ClaimAWGPort(t.Context(), ref, resolve); c != nil || !errors.Is(err, tc.want) || calls != 2 || len(f.kernel.writes) != routes || len(f.nft.writes) != nft ||
				!slices.Equal(f.kernel.authority[authority:], slices.Repeat([]RPDBAction{RPDBCheck}, tc.authorityCalls)) {
				t.Fatal("claim did not refuse unconfirmed route without mutation")
			}
			after, err := os.ReadFile(path)
			if err != nil || !slices.Equal(before, after) {
				t.Fatal("refusal changed the durable journal")
			}
			if tc.opts.phase != 0 && loadTestRecord(t, f.runtime.journal, owner.Slot) != f.record {
				t.Fatal("refusal changed the active owner")
			}
		})
	}
}

func TestAWGPortOpenWitnessRejectsUnownedKernelState(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*awgPortPrepareFixture)
		want   error
	}{
		{"missing table", func(f *awgPortPrepareFixture) { delete(f.nft.tables, f.nft.target) }, ErrNativeGREConflict},
		{"foreign table marker", func(f *awgPortPrepareFixture) { f.changeTable(func(v *nftFakeTable) { v.marker = "foreign" }) }, ErrNativeGREConflict},
		{"identical table with new handle", func(f *awgPortPrepareFixture) { f.changeTable(func(v *nftFakeTable) { v.handle++ }) }, ErrNativeGREConflict},
		{"lost open receipt", func(f *awgPortPrepareFixture) { delete(f.fence.receipts, f.record.Owner.Slot) }, ErrNativeGREConflict},
		{"different live ifindex", func(f *awgPortPrepareFixture) {
			f.fence.link = func(context.Context, Owner, Tunnel) (int, error) { return awgPortFixtureIndex + 1, nil }
		}, ErrNativeGREUnready},
		{"missing lease", func(f *awgPortPrepareFixture) { f.changeTable(func(v *nftFakeTable) { v.lease = false }) }, ErrNativeGREUnready},
		{"expired kernel cutoff", func(f *awgPortPrepareFixture) {
			f.fence.now = func() time.Time { return f.record.ValidUntil.Truncate(time.Second) }
		}, ErrNativeGREUnready},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newAWGPortPrepareFixture(t, awgPortFixtureOptions{phase: Active})
			w, err := f.fence.awgPortOpenWitness(t.Context(), f.drawing.Fence)
			if err != nil || w != (inventoryWitness{handle: 8, index: awgPortFixtureIndex}) {
				t.Fatalf("could not establish baseline witness: %v, %v", w, err)
			}
			tc.change(f)
			w, err = f.fence.awgPortOpenWitness(t.Context(), f.drawing.Fence)
			if w != (inventoryWitness{}) || !errors.Is(err, tc.want) || len(f.nft.writes) != 0 {
				t.Fatalf("unexpected witness on refusal: %v, %v, want %v", w, err, tc.want)
			}
		})
	}
}

func TestRecoveredExecutorPrepareAWGPortReturnsWhileLocksHeld(t *testing.T) {
	for _, tc := range []struct {
		name string
		hold func(*awgPortPrepareFixture) func()
	}{
		{name: "nft", hold: func(f *awgPortPrepareFixture) func() {
			f.fence.mu.Lock()
			return f.fence.mu.Unlock
		}},
		{name: "RPDB", hold: func(f *awgPortPrepareFixture) func() {
			f.routes.mu.Lock()
			return f.routes.mu.Unlock
		}},
		{name: "nft recheck after RPDB", hold: func(f *awgPortPrepareFixture) func() {
			held := make(chan struct{})
			authority := f.routes.authority
			f.routes.authority = func(ctx context.Context, local Endpoint, id JournalIdentity, plan NetlinkPlan, index int, action RPDBAction) (func(), error) {
				release, err := authority(ctx, local, id, plan, index, action)
				if err != nil {
					return nil, err
				}
				return func() {
					release()
					f.fence.mu.Lock()
					close(held)
				}, nil
			}
			return func() {
				select {
				case <-held:
					f.fence.mu.Unlock()
				default:
					t.Error("fixture did not reach the nft recheck")
				}
			}
		}},
		{name: "journal", hold: func(f *awgPortPrepareFixture) func() {
			unlock, err := f.runtime.journal.Lock(t.Context(), f.record.Owner.Slot)
			if err != nil {
				t.Fatal(err)
			}
			return unlock
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newAWGPortPrepareFixture(t, awgPortFixtureOptions{phase: Active})
			release := tc.hold(f)
			ctx, cancel := context.WithTimeout(t.Context(), 300*time.Millisecond)
			defer cancel()
			result := make(chan error, 1)
			go func() {
				result <- f.runtime.PrepareAWGPort(ctx, f.reservation.Ref, func(context.Context, awgports.ReservationRef) (awgports.Reservation, Drawing, error) {
					return f.reservation, f.drawing, nil
				})
			}()
			select {
			case err := <-result:
				release()
				if !errors.Is(err, ErrNativeGREUnready) && !errors.Is(err, context.DeadlineExceeded) {
					t.Fatalf("prepare returned %v, want busy or deadline", err)
				}
			case <-time.After(time.Second):
				// Free the lock and join the worker only after recording the failure.
				t.Error("prepare did not return before the held lock was released")
				release()
				<-result
			}
			if len(f.nft.writes) != 0 || loadTestRecord(t, f.runtime.journal, f.record.Owner.Slot) != f.record {
				t.Fatal("refused preparation changed the fence or journal")
			}
		})
	}
}
