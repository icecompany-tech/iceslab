package awgports

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"testing"
)

// An intentional stale replay must be rejected in-kernel without advancing
// the generation, even if the parent then kills us before journal confirmation.
func checkKernelRetirement(t *testing.T, ctx context.Context, gen uint32, change dnatChange) {
	t.Helper()
	if err := applyDNATChange(ctx, gen, change); err != nil {
		t.Fatal("kernel transaction", err)
	}
	if g, err := readDNATGeneration(ctx); err != nil || g != gen+1 {
		t.Fatal("kernel generation")
	}
	if err := applyDNATChange(ctx, gen, change); !errors.Is(err, errDNATStale) {
		t.Fatal("missing kernel stale refusal", err)
	}
	if g, err := readDNATGeneration(ctx); err != nil || g != gen+1 {
		t.Fatal("stale write")
	}
}

// An old publication stays quarantined until even a fresh process can
// confirm the kernel result. No agent observation can grant the next peer.
func labCleanDNAT(t *testing.T, dir, role string, anchor dnatAnchor, phase func(string)) {
	t.Helper()
	ctx := t.Context()
	checks, writes := 0, 0
	var before uint32
	expected := int64(len(anchor.Scope.Reservations) * 2)
	d := dnatCleanup{generation: labDNATGeneration, inspect: labDNATState, closed: labClosedDNAT}
	d.apply = func(ctx context.Context, gen uint32, change dnatChange) error {
		writes++
		if !((role == "drain" && checks == 1) || (role == "drain-fresh" && checks == 0)) || writes != 1 || len(change.rows) == 0 || int64(portDescriptors.Load()) != expected {
			t.Fatal("unexpected removal")
		}
		if os.Getenv("ICESLAB_E4_PORT_BRIDGE") != "" {
			checkKernelRetirement(t, ctx, gen, change)
			fmt.Printf("DRAINED %d drained_%x\n", gen, change.attempt[:])
		} else {
			var b strings.Builder
			for _, row := range change.rows {
				b.WriteString(drainBatch(row.Proof, row.Instance, change.attempt))
			}
			fmt.Println("DRAIN", gen, base64.StdEncoding.EncodeToString([]byte(b.String())))
		}
		phase("removed")
		return nil
	}
	wait := func(context.Context) error {
		checks++
		busy, err := flowCount()
		if (role != "drain" && role != "drain-stale") || writes != 0 || checks != 1 || err != nil || int64(busy) < expected || int64(portDescriptors.Load()) != expected {
			t.Fatal("unexpected pending state")
		}
		if role == "drain-stale" {
			before, err = labDNATGeneration(ctx)
			if err != nil || before == 0 {
				t.Fatal("generation snapshot")
			}
		}
		fmt.Println("RETAINED")
		phase("drained")
		return nil
	}
	var err error
	if role == "readback" || role == "fabricated" {
		var observed []CleanupEvidence
		s := anchor.Scope
		observed, err = ReadCleanup(ctx, CleanupTarget{Directory: dir, Installation: s.Installation, Node: s.Node, Generation: s.Generation, Boot: s.Boot, Namespace: s.Namespace, Reservations: s.Reservations, Intent: anchor.Intent}, func(ctx context.Context, table string) ([]byte, error) {
			cmd := exec.CommandContext(ctx, "/usr/sbin/nft", "-j", "-a", "-n", "list", "table", "ip", table)
			cmd.Env = []string{"TZ=UTC", "LC_ALL=C"}
			return cmd.Output()
		})
		if err != nil && len(observed) != 0 {
			t.Fatal("partial cleanup evidence")
		}
		if err == nil && (len(observed) != 2 || !observed[0].Valid() || !observed[1].Valid() || observed[0].Scope == observed[1].Scope || observed[0].Attempt != observed[1].Attempt || observed[0].Intent != anchor.Intent || observed[1].Intent != anchor.Intent || observed[0].Reservation != anchor.Scope.Reservations[0].ID || observed[1].Reservation != anchor.Scope.Reservations[1].ID) {
			t.Fatal("wrong cleanup evidence")
		}
	} else {
		err = d.finish(ctx, dir, anchor, wait)
	}
	if portDescriptors.Load() != 0 {
		t.Fatal("cleanup descriptor leak")
	}
	if (role == "drain" || role == "drain-fresh") && os.Getenv("ICESLAB_E4_PORT_BRIDGE") != "" {
		if err != nil || writes != 1 {
			t.Fatal("drain confirmation")
		}
		d.apply = func(context.Context, uint32, dnatChange) error {
			t.Fatal("second drain write")
			return ErrPortCheckUncertain
		}
		if d.finish(ctx, dir, anchor, nil) != nil || portDescriptors.Load() != 0 {
			t.Fatal("drain replay")
		}
		fmt.Println("DRAIN-VERIFIED")
		return
	}
	switch role {
	case "drain-stale":
		after, e := labDNATGeneration(ctx)
		if !errors.Is(err, ErrPortCheckUncertain) || e != nil || after != before+1 || checks != 1 || writes != 0 {
			t.Fatal("missed generation change")
		}
		fmt.Println("STALE")
	case "conflict":
		if !errors.Is(err, ErrPortConflict) || checks != 0 || writes != 0 {
			t.Fatal("foreign listener accepted")
		}
		fmt.Println("CONFLICT")
	case "drain":
		if err != nil || writes != 1 || checks != 1 {
			t.Fatal("unverified cleanup")
		}
		fmt.Println("CLEAN")
	case "fabricated":
		if err == nil || writes != 0 || checks != 0 {
			t.Fatal("foreign cleanup accepted")
		}
		fmt.Println("REFUSED")
	case "readback":
		if err != nil || writes != 0 || checks != 0 {
			t.Fatal("unconfirmed tombstone")
		}
		fmt.Println("CLEAN")
	default:
		t.Fatal("unknown cleanup role")
	}
}
