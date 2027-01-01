//go:build linux

package amneziawg

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/netip"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestNFTDeviceFencePlan(t *testing.T) {
	now := time.Unix(1800000000, 0)
	a := DeviceFenceLease{netip.MustParseAddr("10.77.0.11"), now.Add(10 * time.Second)}
	b := DeviceFenceLease{netip.MustParseAddr("10.77.0.12"), a.Until}
	fresh, err := planNFTUpdate(nil, []DeviceFenceLease{b, a}, time.Time{}, now)
	if err != nil || len(fresh.added) != 2 || fresh.next[0].IP != a.IP || fresh.next[0].key == fresh.next[1].key {
		t.Fatal("initial sets")
	}
	next := DeviceFenceLease{a.IP, a.Until.Add(15 * time.Second)}
	p, err := planNFTUpdate(fresh.next, []DeviceFenceLease{next, b}, a.Until, now)
	if err != nil || len(p.renew) != 1 || len(p.removed) != 1 || p.next[1] != fresh.next[1] || p.next[0].key == fresh.next[0].key {
		t.Fatal("neighbor or cutoff changed")
	}
	for _, bad := range []struct {
		items    []DeviceFenceLease
		previous time.Time
	}{
		{nil, time.Time{}}, {[]DeviceFenceLease{a, a}, time.Time{}}, {[]DeviceFenceLease{next, b}, time.Time{}},
		{[]DeviceFenceLease{next}, a.Until}, {[]DeviceFenceLease{next, b}, a.Until.Add(-time.Second)},
		{[]DeviceFenceLease{a, b}, a.Until}, {[]DeviceFenceLease{{a.IP, now.Add(121 * time.Second)}, b}, a.Until},
		{[]DeviceFenceLease{{netip.MustParseAddr("127.0.0.1"), a.Until}}, time.Time{}},
	} {
		if _, err := planNFTUpdate(fresh.next, bad.items, bad.previous, now); err == nil {
			t.Fatal("invalid transition accepted")
		}
	}
	if _, err := planNFTUpdate(fresh.next, []DeviceFenceLease{next, b}, a.Until, a.Until); err == nil {
		t.Fatal("renewed at expiry")
	}
}

// If the first publication succeeded but its reply was lost, Close must
// prove an independent drop guard despite an empty in-memory roster.
func checkNFTLostReply(t *testing.T, observer *NFTDeviceFence, digest string) {
	t.Helper()
	ctx := t.Context()
	if exec.CommandContext(ctx, "/usr/sbin/ip", "link", "add", V3Interface, "type", "dummy").Run() != nil {
		t.Fatal("second isolated link")
	}
	d, err := NewNFTDeviceFence(ctx, V3Interface, digest)
	if err != nil {
		t.Fatal("second empty fence")
	}
	defer func() { _ = d.Close() }()
	now := time.Now()
	end := now.Add(time.Unix(now.Unix()+18, 0).Sub(now))
	peers := []DeviceFenceLease{{netip.MustParseAddr("10.77.0.13"), end}}
	if d.Replace(ctx, V3Interface, peers) != nil || d.Check(ctx, V3Interface, peers) != nil {
		t.Fatal("second grant missing")
	}
	original := d.table
	d.peers = nil
	if d.Close() != nil || d.Close() != nil || original == d.table {
		t.Fatal("first publication mistaken for a closed link")
	}
	raw, err := observer.nft(ctx, "", "-j", "-a", "-nn", "list", "table", "inet", d.table)
	if err != nil || !d.matches(raw, []DeviceFenceLease{}, time.Now()) {
		t.Fatal("emergency table missing after lost reply")
	}
}

func requireNFTProofNamespace(t *testing.T) {
	t.Helper()
	if os.Getenv("ICESLAB_AWG_FENCE_PROOF") != "1" {
		t.Skip("isolated nft probe only")
	}
	for _, kind := range []string{"net", "mnt", "user"} {
		cur, err := os.Readlink("/proc/thread-self/ns/" + kind)
		if parent := os.Getenv("parent_" + kind); err != nil || parent == "" || parent == cur {
			t.Fatal("namespace missing")
		}
	}
	ctx := t.Context()
	links, err := net.Interfaces()
	if err != nil || len(links) != 1 || links[0].Name != "lo" || os.Geteuid() != 0 {
		t.Fatal("unexpected interfaces")
	}
	for _, family := range []string{"-4", "-6"} {
		out, err := exec.CommandContext(ctx, "/usr/sbin/ip", family, "route", "show", "table", "all", "default").Output()
		if err != nil || len(bytes.TrimSpace(out)) != 0 {
			t.Fatal("default route")
		}
	}
}

// A successful callback must not be able to substitute another link, even
// when the final name is correct. Both test links stay administratively down.
func TestNFTDeviceFenceLaunchIdentity(t *testing.T) {
	requireNFTProofNamespace(t)
	for _, name := range []string{"awg0", V3Interface} {
		launched := false
		d, err := StartNFTDeviceFence(t.Context(), name, os.Getenv("ICESLAB_AWG_FENCE_NFT_SHA256"), func(ctx context.Context) error {
			commands := [][]string{{"link", "add", "temporary0", "type", "dummy"}, {"link", "set", "temporary0", "name", name}}
			if name == "awg0" {
				commands = [][]string{{"link", "add", name, "type", "dummy"}, {"link", "del", name}, {"link", "add", name, "type", "dummy"}}
			}
			for _, args := range commands {
				if err := exec.CommandContext(ctx, "/usr/sbin/ip", args...).Run(); err != nil {
					return err
				}
			}
			launched = true
			return nil
		})
		if !launched || d != nil || !errors.Is(err, errDeviceFence) {
			t.Fatalf("launch identity changed on %s", name)
		}
	}
}

func probeNFTStartup(t *testing.T, allowed bool) {
	t.Helper()
	ctx := t.Context()
	count := func() uint64 {
		t.Helper()
		out, err := exec.CommandContext(ctx, fenceNFT, "-j", "-nn", "list", "chain", "inet", "iceslab_awg0_devices", "guard_oif").Output()
		var view struct {
			Entries []struct {
				Rule struct {
					Expr []struct {
						Counter *struct{ Packets uint64 }
						Drop    json.RawMessage
						Return  json.RawMessage
					}
				}
			} `json:"nftables"`
		}
		if err != nil || json.Unmarshal(out, &view) != nil {
			t.Fatal("startup counter unavailable")
		}
		var total uint64
		for _, obj := range view.Entries {
			var packets uint64
			for _, e := range obj.Rule.Expr {
				if e.Counter != nil {
					packets = e.Counter.Packets
				}
				if (allowed && e.Return != nil) || (!allowed && e.Drop != nil) {
					total += packets
				}
			}
		}
		return total
	}
	conn, err := net.DialUDP("udp4", nil, &net.UDPAddr{IP: net.IPv4(10, 77, 0, 11), Port: 37001})
	if err != nil {
		t.Fatal("startup socket")
	}
	defer func() { _ = conn.Close() }()
	before := count()
	n, err := conn.Write([]byte("startup"))
	if (allowed && (err != nil || n != 7)) || (!allowed && !errors.Is(err, syscall.EPERM)) || count() <= before {
		t.Fatalf("startup packet or counter mismatch, allowed=%t", allowed)
	}
}

// Exercise a transaction prepared in time but submitted after the cutoff.
func TestNFTDeviceFenceKernel(t *testing.T) {
	requireNFTProofNamespace(t)
	ctx := t.Context()
	digest := os.Getenv("ICESLAB_AWG_FENCE_NFT_SHA256")
	if d, err := NewNFTDeviceFence(ctx, "awg0", "invalid"); err == nil || d != nil {
		t.Fatal("untrusted executable accepted")
	}
	started := false
	launch := func(ctx context.Context) error {
		started = true
		for _, args := range [][]string{{"link", "add", "awg0", "type", "dummy"}, {"addr", "add", "10.77.0.1/24", "dev", "awg0"}, {"link", "set", "awg0", "up"}} {
			if err := exec.CommandContext(ctx, "/usr/sbin/ip", args...).Run(); err != nil {
				return err
			}
		}
		// The interface exists and is up but the permanent index fence
		// has not been installed yet. Prove an actual local packet drops.
		probeNFTStartup(t, false)
		return nil
	}
	if d, err := StartNFTDeviceFence(ctx, "awg0", "invalid", launch); d != nil || err == nil || started {
		t.Fatal("untrusted launcher ran")
	}
	d, err := StartNFTDeviceFence(ctx, "awg0", digest, launch)
	if err != nil || !started {
		t.Fatal("cannot deny traffic before link creation", err)
	}
	defer func() { _ = d.Close() }()
	if other, err := NewNFTDeviceFence(ctx, "awg0", digest); other != nil || err == nil {
		t.Fatal("adopted another instance")
	}
	// Truncate discards the monotonic clock. Keep both deadlines, as the
	// live adapter does, even when the lab clock moves during the wait.
	start := time.Now()
	now := start.Add(-time.Duration(start.Nanosecond()))
	a := DeviceFenceLease{netip.MustParseAddr("10.77.0.11"), now.Add(4 * time.Second)}
	b := DeviceFenceLease{netip.MustParseAddr("10.77.0.12"), now.Add(70 * time.Second)}
	initial := []DeviceFenceLease{a, b}
	// A transaction that took longer than the reserved monotonic margin
	// may only install unreachable timers. It must never publish a grant.
	slow, err := planNFTUpdate(nil, initial, time.Time{}, time.Now())
	if err != nil {
		t.Fatal("slow transaction preflight")
	}
	err = d.prepareLimits(ctx, slow, time.Now().Add(-time.Second))
	var failure nftFailureStage
	if !errors.Is(err, errDeviceFence) || !errors.As(err, &failure) || failure != "timer-window" || err.Error() != errDeviceFence.Error() ||
		d.Check(ctx, "awg0", []DeviceFenceLease{}) != nil {
		t.Fatal("late timer transaction accepted or leaked")
	}
	if d.Replace(ctx, "awg0", initial) != nil {
		t.Fatal("grant failed")
	}
	if d.Check(ctx, "awg0", initial) != nil {
		t.Fatal("live readback failed")
	}
	probeNFTStartup(t, true)
	read := func() []byte {
		t.Helper()
		data, err := d.nft(ctx, "", "-j", "-a", "-nn", "list", "table", "inet", d.table)
		if err != nil {
			t.Fatal("ruleset unavailable")
		}
		return data
	}
	raw := read()
	// Every deadline has a distinct hard timeout prepared before the
	// guard can reference it. A delayed activation cannot restart it.
	if !bytes.Contains(raw, []byte(d.peers[0].key+"_limit")) {
		t.Fatal("missing independent kernel deadline")
	}
	for _, bad := range [][2]string{{d.owner, "foreign"}, {"guard_iif", "other"}, {"guard_oif", "other"}, {"10.77.0.11", "10.77.0.14"}, {"prerouting", "postrouting"}, {"drop", "accept"}, {a.Until.UTC().Format(time.DateTime), b.Until.UTC().Format(time.DateTime)}} {
		mutant := bytes.Replace(raw, []byte(bad[0]), []byte(bad[1]), 1)
		if bytes.Equal(mutant, raw) || d.matches(mutant, initial, time.Now()) {
			t.Fatal("changed kernel proof accepted")
		}
	}
	next := []DeviceFenceLease{{a.IP, now.Add(35 * time.Second)}, b}
	p, err := planNFTUpdate(d.peers, next, a.Until, time.Now())
	if err != nil {
		t.Fatal("late test preflight failed")
	}
	// This test specifically exercises a commit after both cutoffs.
	late := a.Until.Add(150 * time.Millisecond)
	for {
		at := time.Now()
		remaining := max(late.Sub(at), late.UTC().Sub(at.UTC()))
		if remaining <= 0 {
			break
		}
		if at.Sub(late) > 5*time.Second || at.UTC().Sub(late.UTC()) > 5*time.Second {
			t.Fatal("clock drift during delayed commit")
		}
		time.Sleep(min(remaining, 100*time.Millisecond))
	}
	installStart := time.Now()
	if err := d.install(ctx, p); err != nil {
		stage := nftFailureStage("unclassified")
		_ = errors.As(err, &stage)
		t.Fatalf("delayed-stage=%s elapsed-ms=%d expired-ms=%d neighbor-ms=%d", string(stage), time.Since(installStart).Milliseconds(), time.Since(a.Until).Milliseconds(), time.Until(b.Until).Milliseconds())
	}
	var proof struct {
		Entries []map[string]nftObject `json:"nftables"`
	}
	if json.Unmarshal(read(), &proof) != nil {
		t.Fatal("delayed proof")
	}
	closed, live := false, false
	for _, obj := range proof.Entries {
		set := obj["set"]
		elems, _ := set["elem"].([]any)
		switch set["name"] {
		case p.next[0].key:
			closed = len(elems) == 0
		case p.next[1].key:
			live = len(elems) == 2
		}
	}
	if !closed || !live || d.Check(ctx, "awg0", next) == nil {
		t.Fatal("expired grant reactivated or neighbor lost")
	}
	if d.Replace(ctx, "awg0", next[1:]) != nil || d.Check(ctx, "awg0", next[1:]) != nil {
		t.Fatal("neighbor could not be retained")
	}
	// Model the kernel committing the preparatory set for A while its
	// reply is lost. The set is unreachable. Compensation must discard
	// only that set and preserve B's timer and successful check.
	orphan, err := planNFTUpdate(d.peers, next, time.Time{}, time.Now())
	if err != nil || len(orphan.added) != 1 || d.prepareLimits(ctx, orphan, time.Now()) != nil {
		t.Fatal("missing unpublished timer")
	}
	if d.Check(ctx, "awg0", next[1:]) == nil {
		t.Fatal("orphaned timer was accepted as a clean table")
	}
	neighbor := d.peers[0]
	if d.Replace(ctx, "awg0", next[1:]) != nil || d.Check(ctx, "awg0", next[1:]) != nil ||
		len(d.peers) != 1 || d.peers[0] != neighbor || d.sealed || d.pendingLimits != "" {
		t.Fatal("unpublished timer broke neighbor compensation")
	}
	// This time publication itself committed. Lose the result before the
	// cached roster is advanced. Only the unchanged neighbor may survive.
	if d.publish(ctx, orphan) != nil || !bytes.Contains(read(), []byte("@"+orphan.added[0].key+"_limit")) {
		t.Fatal("publication setup failed")
	}
	if d.Replace(ctx, "awg0", next) == nil || d.Check(ctx, "awg0", next) == nil {
		t.Fatal("unconfirmed publication authorized a grant")
	}
	if d.Check(ctx, "awg0", next[1:]) == nil || d.Replace(ctx, "awg0", next[1:]) != nil ||
		d.Check(ctx, "awg0", next[1:]) != nil || len(d.peers) != 1 || d.peers[0] != neighbor || d.sealed {
		t.Fatal("lost publication reply broke neighbor compensation")
	}
	// A committed renewal can also lose its final response. Restoring A
	// from the old roster would now incorrectly extend an uncertain grant.
	if d.Replace(ctx, "awg0", next) != nil {
		t.Fatal("renewal setup")
	}
	renewed := []DeviceFenceLease{{a.IP, now.Add(60 * time.Second)}, b}
	extension, err := planNFTUpdate(d.peers, renewed, next[0].Until, time.Now())
	if err != nil || d.publish(ctx, extension) != nil || !bytes.Contains(read(), []byte("@"+extension.next[0].key+"_limit")) {
		t.Fatal("lost renewal setup")
	}
	if d.Replace(ctx, "awg0", next) == nil || d.Replace(ctx, "awg0", renewed) == nil || d.Replace(ctx, "awg0", next[1:]) != nil ||
		d.Check(ctx, "awg0", next[1:]) != nil || len(d.peers) != 1 || d.peers[0] != neighbor || d.sealed {
		t.Fatal("lost renewal restored an uncertain grant or broke neighbor compensation")
	}
	// Stop midway through extension. The activation hook and both A
	// grants are still installed. Neither A may survive compensation.
	if d.Replace(ctx, "awg0", next) != nil {
		t.Fatal("interrupted renewal setup")
	}
	partial, err := planNFTUpdate(d.peers, renewed, next[0].Until, time.Now())
	if err != nil {
		t.Fatal("interrupted renewal plan")
	}
	d.publishing = &partial
	var batch strings.Builder
	d.begin(&batch)
	if d.prepareLimits(ctx, partial, time.Now()) != nil || d.armExtension(ctx, &batch, partial) != nil || !bytes.Contains(read(), []byte("activate")) {
		t.Fatal("activation setup")
	}
	if d.Replace(ctx, "awg0", next[1:]) != nil || d.Check(ctx, "awg0", next[1:]) != nil ||
		len(d.peers) != 1 || d.peers[0] != neighbor || d.sealed || bytes.Contains(read(), []byte("activate")) {
		t.Fatal("interrupted activation broke neighbor compensation")
	}
	// A damaged table must not produce a receipt. The separate emergency
	// drop guard must remain available even with a broken main table.
	var damage strings.Builder
	damage.WriteString("flush chain inet " + d.table + " guard_iif\n")
	if d.commit(ctx, &damage) != nil || d.Check(ctx, "awg0", next[1:]) == nil {
		t.Fatal("unconfirmed rules accepted")
	}
	if d.Replace(ctx, "awg0", next[1:]) == nil {
		t.Error("changed rules overwritten by a new grant")
	}
	if d.DenyAll(ctx, "awg0") != nil || d.Check(ctx, "awg0", []DeviceFenceLease{}) != nil || d.Replace(ctx, "awg0", next[1:]) == nil {
		t.Fatal("emergency isolation failed")
	}
	// Model an unconfirmed create: no guard exists despite the inhibition
	// flag. DenyAll must establish and verify a new guard before success.
	lost := d.table
	if _, err := d.nft(ctx, "", "delete", "table", "inet", lost); err != nil {
		t.Fatal("missing guard setup")
	}
	if d.DenyAll(ctx, "awg0") != nil || d.table == lost || d.Check(ctx, "awg0", []DeviceFenceLease{}) != nil {
		t.Error("failed to retry an unconfirmed emergency close")
	}
	checkNFTLostReply(t, d, digest)
	for _, args := range [][]string{{"link", "set", "awg0", "down"}, {"link", "set", "awg0", "name", "rotated0"}, {"link", "set", "rotated0", "name", "awg0"}} {
		if exec.CommandContext(ctx, "/usr/sbin/ip", args...).Run() != nil {
			t.Fatal("link control failed")
		}
	}
	if d.Check(ctx, "awg0", []DeviceFenceLease{}) == nil {
		t.Fatal("lost link ownership was accepted")
	}
	if d.Close() == nil || d.Close() == nil {
		t.Error("close reported isolation without current ownership")
	}
}
