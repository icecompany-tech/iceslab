package awgports

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/google/uuid"
)

func TestPortArmDeadlineAcrossRequests(t *testing.T) {
	start := time.Now()
	arm := InstallCommand{Nonce: uuid.New(), ArmBeforeMS: start.Add(950 * time.Millisecond).UnixMilli()}
	var p pendingPort
	p.armDeadline = p.submissionDeadline(arm, start)
	p.arm = arm
	if p.armDeadline.UnixMilli() != arm.ArmBeforeMS || !p.armLive(start) || p.armLive(p.armDeadline) {
		t.Fatal("wrong initial arm lifetime")
	}
	next := arm
	next.CommitOf = arm.Nonce
	for range 2 {
		// After a backward wall step, the original elapsed deadline
		// has passed even though the command's UTC cutoff is ahead.
		p.armDeadline = start.Add(100 * time.Millisecond)
		now := start.Add(140 * time.Millisecond)
		if deadline := p.submissionDeadline(next, now); deadline.After(now) || p.armLive(now) {
			t.Fatal("another request restored an expired arm window")
		}
		p.armDeadline = start.Add(time.Second)
		if p.armLive(start.Add(960 * time.Millisecond)) {
			t.Fatal("late UTC cutoff accepted")
		}
		p.armDeadline = time.Time{}
		if !p.submissionDeadline(next, start).IsZero() || p.armLive(start) {
			t.Fatal("missing elapsed deadline was reconstructed")
		}
		next.OpenOf = uuid.New()
	}
}

func TestDNATActivationClaimBarrier(t *testing.T) {
	staged := pendingPort{command: InstallCommand{Nonce: uuid.New(), Installation: uuid.New(), Reservation: uuid.New()}, digest: [32]byte{5}}
	arm := staged.command
	arm.Nonce, arm.ArmBeforeMS, arm.Intent = uuid.New(), time.Now().Add(time.Second).UnixMilli(), fmt.Sprintf("%x", staged.digest)
	commit := arm
	commit.Nonce, commit.CommitOf = uuid.New(), arm.Nonce
	if !staged.accepts(arm) || staged.accepts(commit) {
		t.Fatal("invalid initial sequence")
	}
	staged.arm = arm
	if staged.accepts(arm) || !staged.accepts(commit) {
		t.Fatal("wrong staged command")
	}
	for i := range 7 {
		bad := commit
		switch i {
		case 0:
			bad.CommitOf = uuid.New()
		case 1:
			bad.Nonce = arm.Nonce
		case 2:
			bad.Nonce = staged.command.Nonce
		case 3:
			bad.ArmBeforeMS++
		case 4:
			bad.Reservation = uuid.New()
		case 5:
			bad.Installation = uuid.New()
		case 6:
			bad.First++
		}
		if staged.accepts(bad) {
			t.Fatal("altered commit", i)
		}
	}
	open := commit
	open.OpenOf, open.Nonce = commit.Nonce, uuid.New()
	if staged.accepts(open) {
		t.Fatal("open before confirmation")
	}
	staged.confirmation = commit
	if !staged.accepts(open) || staged.accepts(commit) || staged.accepts(arm) {
		t.Fatal("confirmed phase replay")
	}
	for _, change := range []func(*InstallCommand){
		func(q *InstallCommand) { q.OpenOf = uuid.New() },
		func(q *InstallCommand) { q.CommitOf = uuid.New() },
		func(q *InstallCommand) { q.Nonce = arm.Nonce },
		func(q *InstallCommand) { q.Nonce = commit.Nonce },
		func(q *InstallCommand) { q.Nonce = staged.command.Nonce },
		func(q *InstallCommand) { q.ArmBeforeMS++ },
		func(q *InstallCommand) { q.Installation = uuid.New() },
		func(q *InstallCommand) { q.Last++ },
	} {
		bad := open
		change(&bad)
		if staged.accepts(bad) {
			t.Fatal("mismatched opening")
		}
	}
	for _, event := range []string{"cancel", "close", "cancel-close", "before"} {
		state := new(atomic.Uint32)
		state.Store(claimStaged)
		released := false
		c := PortClaim{state: state, release: func() error { released = true; return nil }}
		other := c
		if event == "before" {
			if other.Close() != nil || !released || c.state.CompareAndSwap(claimStaged, claimSubmitted) {
				t.Fatal("late submission")
			}
			continue
		}
		if !c.state.CompareAndSwap(claimStaged, claimSubmitted) {
			t.Fatal("submission")
		}
		if event != "close" {
			other.retire()
		}
		if other.Close() == nil || released || c.state.Load() == claimSubmitted {
			t.Fatal("released or still eligible after ambiguous send", event)
		}
		c.expire(time.Now().Add(-time.Second))
		if !released {
			t.Fatal("socket leak after cutoff")
		}
	}
}

func TestDNATActivationPacket(t *testing.T) {
	ns, err := currentNetworkNamespace()
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Truncate(time.Second)
	state := dnatState{Identity: dnatIdentity{Table: 42, Gate: 11, Rules: [32]byte{1}}}
	row, err := newDNATIntent(preparePortFixture(ns, now), uuid.New(), state, now)
	if err != nil {
		t.Fatal(err)
	}
	for _, gen := range []uint32{0, ^uint32(0) - 1, ^uint32(0)} {
		if _, err := activationPacket(gen, row, now); err == nil {
			t.Fatal("unverifiable generation")
		}
	}
	for i := 0; i < 7; i++ {
		bad := row
		switch i {
		case 0:
			bad.Instance = uuid.New()
		case 1:
			bad.Proof.Reservation.Last++
		case 2:
			bad.Kernel.Gate = 0
		case 3:
			bad.Proof.TunnelIndex++
		case 4:
			bad.Plan[1]++
		case 5:
			bad.Proof.RouteUntil = now
		case 6:
			bad.Proof.Reservation.Ref.Version++
		}
		if _, err := activationPacket(5, bad, now); err == nil {
			t.Fatal("accepted changed plan", i)
		}
	}
	if _, err := activationPacket(5, row, row.Proof.RouteUntil); err == nil {
		t.Fatal("expired activation")
	}
	pending, err := submissionPacket(5, row, now)
	if err != nil || len(pending.pending) != 1 || binary.NativeEndian.Uint16(pending.data[pending.pending[2]+4:]) != 0xa03 ||
		!bytes.Contains(pending.data, []byte(submissionChain(row.Instance)+"\x00")) || bytes.Contains(pending.data, []byte(permitSet(row.Instance))) ||
		bytes.Contains(pending.data, []byte("activated\x00")) {
		t.Fatal("submission must leave the gate closed")
	}
	if _, err := submissionPacket(^uint32(0)-2, row, now); err == nil {
		t.Fatal("no generation left for activation and close")
	}
	for _, delay := range []time.Duration{0, 2*time.Second + 100*time.Millisecond} {
		p, err := activationPacket(5, row, now.Add(delay))
		if err != nil || len(p.pending) != 3 || binary.BigEndian.Uint32(p.data[24:28]) != 5 {
			t.Fatal("unguarded activation", err)
		}
		consume, one, two := p.pending[2], p.pending[3], p.pending[4]
		if binary.NativeEndian.Uint16(p.data[consume+4:]) != 0xa05 || !bytes.Contains(p.data[consume:one], []byte(submissionChain(row.Instance)+"\x00")) {
			t.Fatal("activation without consumption")
		}
		flags := binary.NativeEndian.Uint16(p.data[one+6:])
		if binary.NativeEndian.Uint16(p.data[one+4:]) != 0xa03 || flags != syscall.NLM_F_REQUEST|syscall.NLM_F_ACK|syscall.NLM_F_CREATE|syscall.NLM_F_EXCL || !bytes.Contains(p.data[one:two], []byte("activated\x00")) {
			t.Fatal("non-exclusive activation")
		}
		ttl := uint64((20*time.Second - delay).Milliseconds())
		if binary.NativeEndian.Uint16(p.data[two+4:]) != 0xa0c || !bytes.Contains(p.data[two:], []byte(permitSet(row.Instance)+"\x00")) || !bytes.Contains(p.data[two:], binary.BigEndian.AppendUint64(nil, ttl)) {
			t.Fatal("wrong permit instance or duration")
		}
	}
}
