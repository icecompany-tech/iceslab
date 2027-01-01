//go:build linux

package server

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/node/internal/dto"
	ng "github.com/icecompany-tech/iceslab/apps/node/internal/nativegre"
)

type abExitSnapshot struct{ value dto.AddressSnapshot }

func (a abExitSnapshot) Snapshot() (dto.AddressSnapshot, bool) { return a.value, true }

// Called on the namespace-checked thread of the lease tunnel lab. The
// underlay and GRE link are simulated. Both firewalls and the exit SNAT are real.
func exerciseABPauseFence(t *testing.T, d personalBridgeDir, cfg Config, channel *abEntryHTTP, exit bool, verifyPeers func()) (resume func(), crash func(func(string)), finish func()) {
	side, suffix := ng.EntrySide, ""
	ingressName, underlayName := "awg0", "out0"
	if exit {
		side, suffix = ng.ExitSide, ".exit"
		ingressName, underlayName = "uplink", "plain0"
	}
	var stat syscall.Stat_t
	if syscall.Stat("/proc/thread-self/ns/net", &stat) != nil {
		t.Fatal("missing isolated network namespace")
	}
	// Host root is unmapped here. Use a private, byte-identical copy
	// of the binary pinned by the launcher before unshare. Keep the
	// production driver's ownership check intact.
	data, err := os.ReadFile("/usr/sbin/nft")
	sum := sha256.Sum256(data)
	binary := filepath.Join(t.TempDir(), "nft")
	if err != nil || hex.EncodeToString(sum[:]) != os.Getenv("ICESLAB_AWG_FENCE_NFT_SHA256") || os.WriteFile(binary, data, 0500) != nil {
		t.Fatal("unverified nft binary")
	}
	driver, err := ng.NewLinuxNFTCommand(binary, stat.Ino)
	if err != nil {
		t.Fatal("entry driver")
	}
	index := func(name string) int {
		i, err := driver.InterfaceIndex(t.Context(), name)
		if err != nil || i <= 0 {
			t.Fatal("missing lab interface")
		}
		return i
	}
	ingress, underlay := index(ingressName), index(underlayName)
	lab := &abEntryLab{}
	read := func(name, revision string) ng.FencePlan {
		d.wait(t, name+".ready", 30*time.Second)
		var p ng.NativeGREPlan
		if json.Unmarshal(d.read(t, name+".plan"), &p) != nil || p.Revision != revision || len(p.Policies) != 1 ||
			p.Policies[0].Source.String() != "10.66.66.2/32" || p.Policies[0].SNAT.String() != "10.77.0.11" {
			t.Fatal("wrong buyer plan")
		}
		now := time.Now()
		pair := ng.NativeGREPair{ID: p.PairID, Approved: true, Entry: p.Entry.NativeGREPairSide, Exit: p.Exit.NativeGREPairSide}
		obs := ng.Observation{Namespace: stat.Ino, Generation: p.Entry.Generation, ObservedAt: now, Token: "ab-veth",
			Claims:    ng.NativeGRELocalResources{NodeID: p.Entry.NodeID},
			Underlay:  ng.Underlay{Interface: underlay, Source: p.Entry.Outer, Peer: p.Exit.Outer, MTU: 1500},
			Origins:   []ng.SelectorOrigin{{Source: p.Policies[0].Source, Interface: ingress}},
			KernelGRE: true, Protocol47: true, IPv4Forward: true, ReversePathOK: true}
		peer := ng.NativeGRELocalResources{NodeID: p.Exit.NodeID, AssignedSNAT: []netip.Addr{p.Policies[0].SNAT}}
		if exit {
			obs.Generation = p.Exit.Generation
			obs.Underlay.Source, obs.Underlay.Peer = p.Exit.Outer, p.Entry.Outer
			obs.Claims = peer
			obs.Origins = nil
			obs.Egress = ng.Egress{Interface: ingress, AssignedIPs: peer.AssignedSNAT}
			peer = ng.NativeGRELocalResources{NodeID: p.Entry.NodeID}
		}
		draw, err := ng.Compile(p, pair, obs, peer, now)
		if err != nil || draw.Fence.Side != side {
			t.Fatal("invalid entry projection")
		}
		agent := func(end ng.NativeGREEnd) ng.NativeGREAgent {
			return ng.NativeGREAgent{NodeID: end.NodeID, Generation: end.Generation, NativeGREv1: true}
		}
		lab.mu.Lock()
		lab.view = obs
		lab.expected = ng.Admission{Plan: p, Pair: pair, Peer: peer, Entry: agent(p.Entry), Exit: agent(p.Exit)}
		lab.mu.Unlock()
		return draw.Fence
	}
	first := read("ab-before", "1")
	if !exit {
		awgBridgeWrite(t, string(d), "ab-link", first.Tunnel.Name)
		d.signal(t, "ab-link.request")
	}
	d.wait(t, "ab-link.ready", 15*time.Second)
	link := index(first.Tunnel.Name)
	owner := first.Owner
	endpoint := ng.Endpoint{Namespace: stat.Ino, NodeID: owner.NodeID, Generation: owner.Generation}
	id := ng.JournalIdentity{Namespace: stat.Ino, NodeID: owner.NodeID, StoreID: uuid.New()}
	ctx := t.Context()
	dir := filepath.Join(t.TempDir(), "routes")
	if ng.InitializeFileJournal(dir, id) != nil {
		t.Fatal("provision A/B journal")
	}
	var gate *ng.LinuxNFTFence
	var runtime *ng.RecoveredExecutor
	open := func() {
		t.Helper()
		lab.dir, lab.id = dir, id
		gate, err = ng.NewLinuxNFTFence(endpoint, id, driver, func(ctx context.Context, o ng.Owner, tunnel ng.Tunnel) (int, error) {
			i, err := driver.InterfaceIndex(ctx, tunnel.Name)
			if err != nil || i != link || o.Slot != owner.Slot || tunnel != first.Tunnel {
				return 0, ng.ErrNativeGREConflict
			}
			return i, nil
		})
		if err != nil {
			t.Fatal("create entry fence")
		}
		runtime, err = ng.OpenRecoveredExecutor(ctx, endpoint, lab, gate, dir, id)
		if err != nil {
			t.Fatal("recover A/B executor")
		}
		opened := runtime
		t.Cleanup(func() {
			stop, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			if opened.Close(stop) != nil {
				t.Error("close A/B executor")
			}
		})
		control, err := ng.NewControl(runtime.Executor, lab.inspect, lab)
		if err != nil {
			t.Fatal("entry control")
		}
		cfg.NativeGRE = control
		mux := http.NewServeMux()
		(&Server{cfg: cfg}).registerNativeGRE(mux)
		channel.mu.Lock()
		channel.routes = mux
		channel.gate, channel.expected, channel.root = gate, first, string(d)
		channel.mu.Unlock()
	}
	open()
	d.signal(t, "ab-before"+suffix+".listening")
	d.wait(t, "ab-before.committed", 20*time.Second)
	channel.check(t, 1, 2, 3)
	lab.assertState(t, first, ng.Active)
	if gate.CheckOpen(ctx, first) != nil {
		t.Fatal("entry not open after commit")
	}
	verifyPeers()
	d.signal(t, "ab-before"+suffix+".configured")
	calls := []int{1, 2, 3, 4}
	var next ng.FencePlan
	var worker *abWorker
	var input abWorkerInput
	crash = func(probe func(string)) {
		if worker == nil {
			return
		}
		d.wait(t, "ab-crash", 15*time.Second)
		verifyPeers()
		channel.mu.Lock()
		channel.routes = nil
		channel.mu.Unlock()
		expiry := os.Getenv("ICESLAB_E4_AWG_AB_EXPIRY") == "1"
		input.Route, input.ExpiredReplay = worker.crash(t, next, expiry)
		d.signal(t, "ab-crash"+suffix+".killed")
		// The kernel permit outlives this process until recovery or cutoff.
		// Wait for packet evidence from the independent observer.
		joint := os.Getenv("ICESLAB_E4_AWG_AB_JOINT") == "1"
		if joint && exit {
			probe("joint")
		}
		d.wait(t, "ab-crash.live", 8*time.Second)
		if joint {
			d.wait(t, "ab-crash.offline.checked", 5*time.Second)
			if !time.Now().Before(next.ValidUntil.Truncate(time.Second)) {
				t.Fatal("AB joint expired")
			}
			verifyPeers()
		}
		if expiry {
			if !joint {
				t.Fatal("AB expiry requires joint outage")
			}
			d.wait(t, "ab-crash.last", 32*time.Second)
			if !time.Now().Before(next.ValidUntil.Truncate(time.Second)) {
				t.Fatal("missed last live probe")
			}
			verifyPeers()
			if exit {
				probe("expired")
			}
			d.wait(t, "ab-crash.elapsed.checked", 18*time.Second)
			if time.Now().Before(next.ValidUntil) {
				t.Fatal("early AB expiry")
			}
			verifyPeers()
		}
		replacement := startABWorker(t, input)
		d.signal(t, "ab-crash"+suffix+".closed")
		if joint && exit {
			probe("isolated")
		}
		d.wait(t, "ab-crash.probed", 10*time.Second)
		channel.mu.Lock()
		if expiry {
			var result string
			if replacement.conn.SetDeadline(time.Now().Add(3*time.Second)) != nil || replacement.out.Encode("replay-expired") != nil || replacement.in.Decode(&result) != nil || result != "expired-closed" {
				t.Fatal("missing expired replay proof")
			}
		} else {
			channel.routes = replacement.replayRoute(cfg)
		}
		channel.mu.Unlock()
		d.signal(t, "ab-crash"+suffix+".ready")
		d.wait(t, "ab-crash.rejected", 8*time.Second)
		if !expiry {
			calls = append(calls, -1)
		}
		channel.check(t, calls...)
		lab.assertState(t, next, ng.Closed)
		verifyPeers()
		d.signal(t, "ab-crash"+suffix+".checked")
		d.wait(t, "ab-crash.verified", 8*time.Second)
		channel.mu.Lock()
		channel.routes = nil
		channel.mu.Unlock()
		if replacement.conn.SetDeadline(time.Now().Add(3*time.Second)) != nil ||
			replacement.out.Encode("stop") != nil || replacement.cmd.Wait() != nil {
			t.Fatal("replacement did not shut down cleanly")
		}
		open()
		lab.assertState(t, next, ng.Closed)
		if gate.CheckOpen(ctx, next) != ng.ErrNativeGREUnready || !abRecoveryWindow(next.ValidUntil, expiry) {
			t.Fatal("wrong crash recovery window")
		}
		channel.mu.Lock()
		channel.expected = next
		channel.recovered = true
		channel.expired = expiry
		if !expiry {
			registerABClosedInventory(channel.routes, cfg, gate, next, false)
			calls = append(calls, 5)
		}
		channel.mu.Unlock()
		verifyPeers()
		d.signal(t, "ab-crash"+suffix+".done")
	}
	resume = func() {
		d.wait(t, "ab-pause", 30*time.Second)
		channel.check(t, calls...)
		lab.assertState(t, first, ng.Closed)
		if gate.CheckOpen(ctx, first) == nil {
			t.Fatal("entry did not close on lost ACK")
		}
		// The first revoke committed locally, but Entry lost its response.
		// Restart both route executors before the panel retries. Pin the
		// same generation so a generation mismatch cannot reject the replay.
		channel.mu.Lock()
		channel.routes = nil
		channel.mu.Unlock()
		if runtime.Close(ctx) != nil {
			t.Fatal("stop first A/B executor")
		}
		lab.mu.Lock()
		fresh := &abEntryLab{view: lab.view, expected: lab.expected}
		lab.mu.Unlock()
		lab = fresh
		open()
		lab.assertState(t, first, ng.Closed)
		d.signal(t, "ab-pause"+suffix+".reopened")
		d.wait(t, "ab-pause.rejected", 10*time.Second)
		calls = append(calls, -1)
		channel.check(t, calls...)
		lab.assertState(t, first, ng.Closed)
		if gate.CheckOpen(ctx, first) != ng.ErrNativeGREUnready || !time.Now().Before(first.ValidUntil.Truncate(time.Second)) {
			t.Fatal("stale prepare reopened A/B route or ran too late")
		}
		verifyPeers()
		d.signal(t, "ab-pause"+suffix+".configured")
		if !exit {
			calls = append(calls, -4, 4)
		}
		prior := first
		revision := "2"
		if os.Getenv("ICESLAB_E4_AWG_AB_INTERRUPT") == "1" {
			partial := read("ab-interrupted", "2")
			if partial.Owner.Slot != owner.Slot || partial.Owner.AttemptID == owner.AttemptID {
				t.Fatal("wrong interrupted owner")
			}
			channel.check(t, calls...)
			lab.assertState(t, first, ng.Closed)
			var inventory http.HandlerFunc
			if exit {
				var view abExitSnapshot
				if json.Unmarshal(d.read(t, "ab-interrupted.inventory"), &view.value) != nil || view.value.NodeID != partial.Owner.NodeID.String() {
					t.Fatal("invalid interrupted inventory")
				}
				cfg.AddressInventory = view
				inventory = (&Server{cfg: cfg}).handleAddressInventory
			}
			channel.mu.Lock()
			channel.addresses = inventory
			channel.partial = true
			channel.expected = partial
			channel.mu.Unlock()
			d.signal(t, "ab-interrupted"+suffix+".listening")
			d.wait(t, "ab-interrupted.killed", 15*time.Second)
			before := len(calls)
			calls = append(calls, 1, 2)
			phase := ng.Prepared
			if exit {
				calls = append(calls, 3)
				phase = ng.Active
			}
			channel.check(t, calls...)
			lab.assertState(t, partial, phase)
			stateErr := gate.CheckOpen(ctx, partial)
			if exit && stateErr != nil || !exit && stateErr != ng.ErrNativeGREUnready || !time.Now().Before(partial.ValidUntil.Truncate(time.Second)) {
				t.Fatal("wrong partial permit")
			}
			verifyPeers()
			d.signal(t, "ab-interrupted"+suffix+".configured")
			d.wait(t, "ab-interrupted.recovered", 20*time.Second)
			calls = append(calls, 4)
			channel.check(t, calls...)
			lab.assertState(t, partial, ng.Closed)
			if gate.CheckOpen(ctx, partial) != ng.ErrNativeGREUnready || !time.Now().Before(partial.ValidUntil.Truncate(time.Second)) {
				t.Fatal("wrong rollback permit")
			}
			verifyPeers()
			channel.mu.Lock()
			channel.partial = false
			if os.Getenv("ICESLAB_E4_AWG_AB_BUSY") == "1" {
				registerABClosedInventory(channel.routes, cfg, gate, partial, true)
				calls = append(calls, 5)
			}
			channel.extraCalls = len(calls) - before
			if os.Getenv("ICESLAB_E4_AWG_AB_BUSY") == "1" {
				channel.extraCalls++ // late revoke of revision 2
			}
			channel.mu.Unlock()
			d.signal(t, "ab-interrupted"+suffix+".closed")
			prior = partial
			revision = "3"
		}
		next = read("ab-resumed", revision)
		channel.check(t, calls...)
		lab.assertState(t, prior, ng.Closed)
		if next.Owner.Slot != owner.Slot || next.Owner.AttemptID == prior.Owner.AttemptID || next.Owner.Digest == prior.Owner.Digest ||
			!time.Now().Before(prior.ValidUntil) || index(ingressName) != ingress {
			t.Fatal("changed scope or expired prior permit")
		}
		verifyPeers()
		if os.Getenv("ICESLAB_E4_AWG_AB_CRASH") == "1" {
			channel.mu.Lock()
			channel.routes = nil
			channel.mu.Unlock()
			if runtime.Close(ctx) != nil {
				t.Fatal("handoff journal to worker")
			}
			lab.mu.Lock()
			input = abWorkerInput{Dir: dir, Binary: binary, ID: id, View: lab.view, Expected: lab.expected, Plan: next, Link: link}
			lab.mu.Unlock()
			worker = startABWorker(t, input)
		}
		channel.mu.Lock()
		if worker != nil {
			channel.routes = worker.routes(cfg)
		}
		channel.expected = next
		channel.mu.Unlock()
		d.signal(t, "ab-resumed"+suffix+".listening")
		d.wait(t, "ab-resumed.committed", 20*time.Second)
		// Both stale withdrawals must leave the latest owner active.
		calls = append(calls, 1, 2, 3, 4)
		if os.Getenv("ICESLAB_E4_AWG_AB_BUSY") == "1" {
			calls = append(calls, 4)
			if gate.CheckOpen(ctx, prior) == nil || !time.Now().Before(prior.ValidUntil.Truncate(time.Second)) {
				t.Fatal("old reservation reopened or expired")
			}
		}
		channel.check(t, calls...)
		if worker == nil {
			lab.assertState(t, next, ng.Active)
			if gate.CheckOpen(ctx, first) == nil || gate.CheckOpen(ctx, next) != nil {
				t.Fatal("stale entry ownership")
			}
		}
		d.signal(t, "ab-resumed"+suffix+".configured")
	}
	finish = func() {
		channel.check(t, append(calls, 4)...)
		lab.assertState(t, next, ng.Closed)
		if gate.CheckOpen(ctx, next) != ng.ErrNativeGREUnready {
			t.Fatal("final route still open")
		}
		if exit {
			d.signal(t, "ab-exit.checked")
		} else {
			d.signal(t, "ab-entry.checked")
		}
	}
	return resume, crash, finish
}
