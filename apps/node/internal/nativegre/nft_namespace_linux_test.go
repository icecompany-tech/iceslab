package nativegre

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// In the disposable user namespace host root is unmapped. The launcher
// checks root ownership before unshare. This constructor is test-only.
func namespaceNFTCommand(ns uint64) (*LinuxNFTCommand, error) {
	info, err := os.Lstat(InventoryNFTBinary)
	if err != nil || ns == 0 || !info.Mode().IsRegular() || info.Mode().Perm()&0o111 == 0 || info.Mode().Perm()&0o022 != 0 {
		return nil, ErrNFTFence
	}
	return &LinuxNFTCommand{binary: InventoryNFTBinary, namespace: ns}, nil
}

type executableInfo struct {
	os.FileInfo
	uid  uint32
	mode os.FileMode
}

func (i executableInfo) Mode() os.FileMode { return i.mode }
func (i executableInfo) Sys() any          { return &syscall.Stat_t{Uid: i.uid} }

func TestInventoryNFTExecutable(t *testing.T) {
	if !trustedNFTExecutable(executableInfo{mode: 0755}) {
		t.Fatal("trusted executable refused")
	}
	for _, info := range []executableInfo{{uid: 65534, mode: 0755}, {uid: 1, mode: 0755}, {mode: 0775}, {mode: 0757}, {mode: 0644}, {mode: os.ModeSymlink | 0755}, {mode: os.ModeDir | 0755}} {
		if trustedNFTExecutable(info) {
			t.Fatal("untrusted executable accepted")
		}
	}
}

type diagnosticNFT struct{ *LinuxNFTCommand }

func (d diagnosticNFT) Apply(ctx context.Context, batch []byte) error {
	err := d.LinuxNFTCommand.Apply(ctx, batch)
	if err == nil {
		return nil
	}
	unlock, lockErr := d.lockedThread()
	if lockErr != nil {
		return err
	}
	defer unlock()
	cmd := exec.CommandContext(ctx, d.binary, "-c", "-f", "-")
	cmd.Env = []string{"LC_ALL=C", "TZ=UTC"}
	cmd.Stdin = bytes.NewReader(batch)
	detail, _ := cmd.CombinedOutput()
	return fmt.Errorf("%w: %s", err, detail)
}

func TestLinuxNFTFenceNamespace(t *testing.T) {
	if os.Getenv("ICESLAB_NATIVEGRE_NFT_LIVE") != "1" {
		t.Skip("requires an explicitly isolated user and network namespace")
	}
	for _, kind := range []string{"net", "user"} {
		parent := os.Getenv("ICESLAB_NATIVEGRE_PARENT_" + strings.ToUpper(kind))
		current, err := os.Readlink("/proc/self/ns/" + kind)
		if err != nil || !strings.HasPrefix(parent, kind+":[") || current == parent {
			t.Fatalf("unsafe %s namespace", kind)
		}
	}
	ifaces, err := net.Interfaces()
	if err != nil || len(ifaces) != 1 || ifaces[0].Name != "lo" {
		t.Fatal("unsafe initial interface inventory")
	}
	for _, family := range []string{"-4", "-6"} {
		out, err := exec.CommandContext(t.Context(), "ip", family, "-j", "route", "show", "default").Output()
		if err != nil || strings.TrimSpace(string(out)) != "[]" {
			t.Fatal("unsafe default route")
		}
	}
	info, err := os.Stat("/proc/self/ns/net")
	if err != nil {
		t.Fatal(err)
	}
	namespace := info.Sys().(*syscall.Stat_t).Ino
	driver, err := namespaceNFTCommand(namespace)
	if err != nil {
		t.Fatal(err)
	}
	foreignName := "ilng_0000000000000000_00000000000000000000000000000001"
	if err := driver.Apply(t.Context(), []byte("create table inet "+foreignName+" { comment \"parallel fixture\"; }\n")); err != nil {
		t.Fatal(err)
	}
	foreignBefore, err := driver.Table(t.Context(), foreignName)
	if err != nil {
		t.Fatal(err)
	}
	for i, side := range []Side{EntrySide, ExitSide} {
		t.Run(fmt.Sprint(side), func(t *testing.T) {
			f := testFixture()
			f.now = time.Now().UTC()
			f.plan.IssuedAt = f.now
			f.plan.ValidUntil = f.now.Add(4400 * time.Millisecond)
			f.plan.LinkID = testID(byte(60 + i))
			local, peer := f.entry, f.exit
			if side == ExitSide {
				local, peer = peer, local
				local.Egress.Interface = ifaces[0].Index
			} else {
				local.Origins[0].Interface = ifaces[0].Index
			}
			local.Namespace, local.ObservedAt = namespace, f.now
			drawing, err := Compile(f.plan, f.pair, local, peer.Claims, f.now)
			if err != nil {
				t.Fatal(err)
			}
			name := drawing.Fence.Tunnel.Name
			// The test exercises nftables, not GRE transport. A dummy device
			// supplies one real kernel ifindex for the synthetic owner.
			link := exec.CommandContext(t.Context(), "ip", "link", "add", "name", name, "type", "dummy")
			if out, err := link.CombinedOutput(); err != nil {
				t.Fatalf("synthetic dummy link unavailable: %v %s", err, out)
			}
			id := JournalIdentity{StoreID: testID(byte(64 + i)), NodeID: local.Claims.NodeID, Namespace: namespace}
			endpoint := Endpoint{Namespace: namespace, NodeID: id.NodeID, Generation: local.Generation}
			backend, err := NewLinuxNFTFence(endpoint, id, diagnosticNFT{driver}, func(ctx context.Context, owner Owner, tunnel Tunnel) (int, error) {
				if owner != drawing.Fence.Owner || tunnel != drawing.Fence.Tunnel {
					return 0, ErrNativeGREConflict
				}
				return driver.InterfaceIndex(ctx, name)
			})
			if err != nil {
				t.Fatal(err)
			}
			ctx := t.Context()
			if err := backend.FenceClosed(ctx, drawing.Fence); err != nil {
				t.Fatalf("closed projection: %v", err)
			}
			staged, err := backend.lookup(ctx, drawing.Fence.Owner.Slot)
			if err != nil {
				t.Fatal(err)
			}
			if err := backend.OpenOwned(ctx, drawing.Fence); err != nil {
				nftTestRuleDetails(t, backend, drawing.Fence)
				t.Fatalf("activate: %v", err)
			}
			if err := backend.CheckOpen(ctx, drawing.Fence); err != nil {
				t.Fatalf("active projection: %v", err)
			}
			// The old handle must not identify either the replacement or the
			// unrelated table. The transaction must fail as a unit.
			if err := backend.replace(ctx, staged.handle, nftCapsule{Plan: drawing.Fence, State: nftSpent}, 0); err == nil {
				t.Fatal("stale handle authorized a replacement")
			}
			if err := backend.CheckOpen(ctx, drawing.Fence); err != nil {
				t.Fatalf("stale handle changed the current permit: %v", err)
			}
			time.Sleep(time.Until(f.plan.ValidUntil.Truncate(time.Second)) + 100*time.Millisecond)
			expired, err := backend.lookup(ctx, drawing.Fence.Owner.Slot)
			if err != nil || expired.lease || expired.capsule.State != nftOpened {
				t.Fatalf("kernel timeout did not autonomously remove the lease: %v", err)
			}
			if err := backend.OpenOwned(ctx, drawing.Fence); !errors.Is(err, ErrNativeGREUnready) {
				t.Fatalf("expired owner reopened: %v", err)
			}
			path := filepath.Join(t.TempDir(), "journal")
			if err := InitializeFileJournal(path, id); err != nil {
				t.Fatal(err)
			}
			if err := os.Remove(filepath.Join(path, journalFile)); err != nil {
				t.Fatal(err)
			}
			runtime, err := OpenRecoveredExecutor(ctx, endpoint, &fakeKernel{}, backend, path, id)
			if runtime != nil || !errors.Is(err, ErrJournalUnavailable) {
				t.Fatalf("missing journal opened a runtime: %v", err)
			}
			spent, err := backend.lookup(ctx, drawing.Fence.Owner.Slot)
			if err != nil || spent.lease || spent.capsule.State != nftSpent {
				t.Fatalf("closed fence did not remain installed: %v", err)
			}
		})
	}
	foreignAfter, err := driver.Table(t.Context(), foreignName)
	if err != nil || !bytes.Equal(foreignBefore, foreignAfter) {
		t.Fatalf("unrelated table changed: %v", err)
	}
}

func nftTestRuleDetails(t *testing.T, backend *LinuxNFTFence, plan FencePlan) {
	t.Helper()
	name := backend.tableName(plan.Owner.LinkID)
	raw, err := backend.driver.Table(t.Context(), name)
	if err != nil {
		return
	}
	rows, _ := nftRows(raw)
	current, _ := nftContents(rows, name)
	for i, rule := range nftFenceRules(plan, plan.ValidUntil.Truncate(time.Second)) {
		actual := current.rules[rule.chain]
		if len(actual) == 0 {
			return
		}
		current.rules[rule.chain] = actual[1:]
		if !backend.sameRule(t.Context(), actual[0].Expr, rule.terms) {
			got, _ := json.Marshal(actual[0].Expr)
			var wanted []nftExpr
			for _, term := range rule.terms {
				wanted = append(wanted, term.expr)
			}
			want, _ := json.Marshal(wanted)
			t.Logf("synthetic rule %d in %s\n got %s\nwant %s", i, rule.chain, got, want)
			return
		}
	}
}
