package awgports

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/google/uuid"
)

// Test-only local issuer. In production, ARM and COMMIT must come
// from separate, correlated mTLS requests.
func (w dnatInstaller) install(ctx context.Context, l *dnatLog, scope dnatScope, claim *PortClaim, pin func(dnatAnchor) error) error {
	// This lab's observer is wholly local.
	claim.local = claim.observe
	var a pendingPort
	if err := w.prepare(ctx, l, scope, claim, pin, &a); err != nil {
		return err
	}
	ctrl, err := lockDNAT(filepath.Join(w.authority.root, "controller", scope.Installation.String()))
	if err != nil {
		return err
	}
	defer ctrl.Close()
	a.armDeadline = time.Now().Add(time.Second)
	a.arm.ArmBeforeMS = a.armDeadline.UnixMilli()
	if err := a.activate(ctx, w.authority, l, ctrl, stagePort); err != nil {
		return err
	}
	if err := a.activate(ctx, w.authority, l, ctrl, confirmPort); err != nil {
		return err
	}
	return a.activate(ctx, w.authority, l, ctrl, openPort)
}

// Called only inside the isolated DNAT topology, before its first grant.
// The fault injected here is loss of the result after a real kernel commit.
func checkActivationOrdering(t *testing.T, ns uint64, index func(string) int) {
	t.Helper()
	ctx := t.Context()
	bin, _, err := receiptNFT(os.Getenv("ICESLAB_DNAT_NFT_SHA256"), nil)
	if err != nil {
		t.Fatal("nft image")
	}
	defer bin.Close()
	run := func(data string) {
		cmd := receiptCommand(ctx, bin, "-f", "-")
		cmd.Stdin = strings.NewReader(data)
		if cmd.Run() != nil {
			t.Fatal("private ruleset")
		}
	}
	generation := func() uint32 {
		n, e := readDNATGeneration(ctx)
		if e != nil || n == 0 {
			t.Fatal("generation")
		}
		return n
	}
	for i, mode := range []string{"lost", "close", "replace", "recover", "local-change", "elapsed"} {
		proof := preparePortFixture(ns, time.Now().UTC())
		proof.Reservation.LocalIP = netip.MustParseAddr("198.51.100.11")
		proof.SNAT = proof.Reservation.LocalIP
		port := uint16(24691 + i)
		proof.Reservation.First, proof.Reservation.Last = port, port
		proof.UplinkName = "br0"
		proof.Uplink = index("br0")
		proof.TunnelIndex = index("rsa0")
		claim, e := ClaimAWGPort(ctx, proof.Reservation.Ref, func(context.Context, ReservationRef) (ExitObservation, error) { return proof, nil })
		if e != nil {
			t.Fatal("activation claim")
		}
		defer claim.Close()
		plan, e := claim.dnat(ctx)
		if e != nil {
			t.Fatal("initial claim")
		}
		run(plan)
		state, e := labDNATState(ctx, proof, claim.instance)
		if e != nil {
			t.Fatal("initial table")
		}
		row, e := newDNATIntent(proof, claim.instance, state, time.Now())
		if e != nil {
			t.Fatal("prepared fingerprint")
		}
		var recoverClosed func(uint32)
		if mode == "recover" {
			dir := t.TempDir()
			if os.Chmod(dir, 0700) != nil {
				t.Fatal("private log")
			}
			rows := []dnatIntent{row}
			scope, e := controllerScope(uuid.New(), rows)
			if e != nil {
				t.Fatal("recovery scope")
			}
			log, e := lockDNAT(dir)
			if e != nil {
				t.Fatal("intent lock")
			}
			sum, e := log.save(scope, rows)
			if log.Close() != nil || e != nil {
				t.Fatal("save intent before submission")
			}
			anchor := dnatAnchor{Scope: scope, Intent: sum}
			recoverClosed = func(prior uint32) {
				for range 2 {
					if recoverDNAT(ctx, dir, anchor, labDNATState, readDNATGeneration, applyDNATChange) != nil || generation() != prior+1 {
						t.Fatal("journal recovery did not close once")
					}
				}
			}
		}
		gen := generation()
		arm := func(gen uint32) *dnatPacket {
			p, e := activationPacket(gen, row, time.Now())
			if e != nil {
				t.Fatal("activation packet")
			}
			return p
		}
		send := func(p *dnatPacket) error { return sendDNATPacket(ctx, func() (*dnatPacket, error) { return p, nil }) }
		if send(arm(gen)) == nil || generation() != gen {
			t.Fatal("activated before submission")
		}
		submit, e := submissionPacket(gen, row, time.Now())
		if e != nil || send(submit) != nil || generation() != gen+1 {
			t.Fatal("closed submission")
		}
		gen++
		pending, e := labDNATState(ctx, proof, claim.instance)
		if e != nil || pending != (dnatState{Identity: row.Kernel, Pending: true}) {
			t.Fatal("submission opened permit")
		}
		again, e := submissionPacket(gen, row, time.Now())
		if e != nil || send(again) == nil || generation() != gen {
			t.Fatal("resubmitted claim")
		}
		packet := arm(gen)
		table := dnatTable(proof)
		if !claim.state.CompareAndSwap(claimStaged, claimSubmitted) {
			t.Fatal("claim state")
		}
		if mode == "replace" {
			run("delete table ip " + table + "\n")
			run(plan)
			next := generation()
			if !errors.Is(send(packet), errDNATStale) || generation() != next {
				t.Fatal("stale generation adopted replacement")
			}
			changed, e := labDNATState(ctx, proof, claim.instance)
			if e != nil || changed.Identity.Table == row.Kernel.Table || changed.Activated || changed.Permitted || changed.Withdrawn {
				t.Fatal("replacement changed")
			}
			run("delete table ip " + table + "\n")
			continue
		}
		if mode == "recover" {
			recoverClosed(gen)
			if !errors.Is(send(packet), errDNATStale) {
				t.Fatal("stale activation after recovery")
			}
		} else if mode == "close" {
			if applyDNATChange(ctx, gen, dnatChange{rows: []dnatIntent{row}, cancelPending: true}) != nil {
				t.Fatal("preemptive close")
			}
			if !errors.Is(send(packet), errDNATStale) {
				t.Fatal("stale activation after close")
			}
		} else {
			if send(packet) != nil {
				t.Fatal("kernel activation")
			}
			live, e := labDNATState(ctx, proof, claim.instance)
			if e != nil || live != (dnatState{Identity: row.Kernel, Activated: true, Permitted: true}) {
				t.Fatal("missing real grant")
			}
			end := time.Now().Add(time.Second)
			a := pendingPort{armDeadline: end, arm: InstallCommand{ArmBeforeMS: end.UnixMilli()}}
			if mode == "elapsed" {
				// The kernel has opened the gate but the elapsed budget
				// is gone. A still-future UTC cutoff must not save it.
				a.armDeadline = time.Now().Add(-time.Millisecond)
				claim.local = func(context.Context, ReservationRef) (ExitObservation, error) { return proof, nil }
				if a.arm.ArmBeforeMS <= time.Now().UnixMilli() ||
					!errors.Is(a.finishActivation(ctx, claim, row, gen, labDNATState, func() bool { return true }, nil), ErrPortCheckUncertain) ||
					generation() != gen+2 {
					t.Fatal("elapsed grant was acknowledged or not closed")
				}
			}
			if mode == "local-change" {
				reads := 0
				claim.observe = func(context.Context, ReservationRef) (ExitObservation, error) {
					t.Fatal("issuer contacted with an open permit")
					return ExitObservation{}, ErrPortCheckUncertain
				}
				claim.local = func(context.Context, ReservationRef) (ExitObservation, error) {
					reads++
					changed := proof
					changed.TunnelIndex++
					return changed, nil
				}
				if !errors.Is(a.finishActivation(ctx, claim, row, gen, labDNATState, func() bool { return true }, nil), ErrPortCheckUncertain) || reads != 1 || generation() != gen+2 {
					t.Fatal("local change did not cause one withdrawal")
				}
			}
			if claim.Close() == nil {
				t.Fatal("release while result unknown")
			}
			fd, e := syscall.Socket(syscall.AF_INET, syscall.SOCK_DGRAM|syscall.SOCK_CLOEXEC, 0)
			if e != nil {
				t.Fatal("bind probe")
			}
			e = syscall.Bind(fd, &syscall.SockaddrInet4{Addr: proof.Reservation.LocalIP.As4(), Port: int(port)})
			syscall.Close(fd)
			if !errors.Is(e, syscall.EADDRINUSE) {
				t.Fatal("sockets released before close")
			}
			if mode == "lost" {
				lost, cancel := context.WithCancel(ctx)
				cancel()
				if !errors.Is(a.finishActivation(lost, claim, row, gen, labDNATState, func() bool { return true }, context.Canceled), context.Canceled) {
					t.Fatal("uncertain grant did not close")
				}
			}
		}
		fresh := generation()
		if send(arm(fresh)) == nil || generation() != fresh {
			t.Fatal("reopened at fresh generation")
		}
		closed, e := labDNATState(ctx, proof, claim.instance)
		if e != nil || closed != (dnatState{Identity: row.Kernel, Activated: true, Withdrawn: true}) {
			t.Fatal("missing tombstone")
		}
		run("delete table ip " + table + "\n")
	}
	checkLiveClaimWithdrawal(t, ns, index)
	fmt.Println("ARM-ORDER-CHECKED")
}

// Keep the installer alive for the entire withdrawal. The socket owner
// must yield only after the exact close, before cleanup acquires its binds.
func checkLiveClaimWithdrawal(t *testing.T, ns uint64, index func(string) int) {
	ctx := t.Context()
	exe, e := os.Executable()
	if e != nil {
		t.Fatal("executable")
	}
	root := filepath.Dir(exe)
	p := preparePortFixture(ns, time.Now().UTC())
	p.Reservation.LocalIP = netip.MustParseAddr("198.51.100.11")
	p.SNAT = p.Reservation.LocalIP
	p.Reservation.First, p.Reservation.Last = 24701, 24701
	p.UplinkName = "br0"
	p.Uplink = index("br0")
	p.TunnelIndex = index("rsa0")
	claim, e := ClaimAWGPort(ctx, p.Reservation.Ref, func(context.Context, ReservationRef) (ExitObservation, error) { return p, nil })
	if e != nil {
		t.Fatal("live claim")
	}
	defer claim.Close()
	s, e := OpenReceiptSource(root, p.NodeID, p.Generation, os.Getenv("ICESLAB_DNAT_NFT_SHA256"))
	if e != nil {
		t.Fatal("live authority")
	}
	id := uuid.New()
	dir := filepath.Join(root, "agent", id.String())
	ctrl := filepath.Join(root, "controller", id.String())
	if os.Mkdir(dir, 0700) != nil || os.Mkdir(ctrl, 0700) != nil {
		t.Fatal("installation directories")
	}
	l, e := lockDNAT(dir)
	if e != nil {
		t.Fatal("installation lock")
	}
	scope := dnatScope{Installation: id, Node: p.NodeID, Generation: p.Generation, Boot: s.boot, Namespace: ns, Reservations: []ReservationRef{p.Reservation.Ref}}
	var digest [32]byte
	install := dnatInstaller{authority: s}
	err := install.install(ctx, l, scope, claim, func(a dnatAnchor) error {
		c, e := lockDNAT(ctrl)
		if e != nil {
			return e
		}
		defer c.Close()
		digest = a.Intent
		return c.pin(scope, a)
	})
	if l.Close() != nil || err != nil {
		t.Fatal("install with live owner", err)
	}
	res := p.Reservation.Ref.ID
	if s.CheckPermit(ctx, id, res, p.Generation, p.mappingDigest(), digest) != nil || claim.Close() == nil {
		t.Fatal("live permit or retention")
	}
	w := WithdrawalSource{Authority: s}
	bad := digest
	bad[0] ^= 1
	if w.Withdraw(ctx, id, res, p.Generation, 3, p.mappingDigest(), bad) == nil {
		t.Fatal("foreign withdrawal")
	}
	select {
	case <-claim.Done():
		t.Fatal("released on wrong intent")
	default:
	}
	if err := w.Withdraw(ctx, id, res, p.Generation, 3, p.mappingDigest(), digest); err != nil {
		t.Fatal("live claim blocked cleanup", err)
	}
	select {
	case <-claim.Done():
	default:
		t.Fatal("still bound after withdrawal")
	}
	receipt, e := s.Read(ctx, id, res)
	if e != nil || receipt.Intent != digest || receipt.Attempt == uuid.Nil || !time.Now().Before(p.RouteUntil.Add(-time.Second)) {
		t.Fatal("receipt before expiry")
	}
}
