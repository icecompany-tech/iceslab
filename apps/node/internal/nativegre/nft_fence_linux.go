package nativegre

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/google/uuid"
)

var ErrNFTFence = errors.New("native GRE nftables fence unavailable")

const (
	maxNFTOutput    = 8 << 20
	nftCommitBudget = 500 * time.Millisecond
	nftNamePrefix   = "ilng_"
)

// NFTDriver confines reads and one atomic transaction to the verified
// namespace. Instances operating one installation must share the journal
// lease. Tables belonging to the installation are exclusively managed.
type NFTDriver interface {
	Tables(context.Context) ([]byte, error)
	Table(context.Context, string) ([]byte, error)
	Apply(context.Context, []byte) error
	InterfaceIndex(context.Context, string) (int, error)
}

// OwnedGRETunnel verifies the current link owner marker, device, GRE key,
// endpoints, addresses, underlay and MTU, and returns the live ifindex.
// A same-named replacement or foreign interface must be rejected.
type OwnedGRETunnel func(context.Context, Owner, Tunnel) (int, error)

type LinuxNFTFence struct {
	receipts map[Slot]nftSnapshot // successful transactions read back by this writer
	local    Endpoint
	id       JournalIdentity
	driver   NFTDriver
	link     OwnedGRETunnel
	now      func() time.Time
	mu       sync.Mutex
}

var _ RecoveryFenceBackend = (*LinuxNFTFence)(nil)

func NewLinuxNFTFence(local Endpoint, id JournalIdentity, driver NFTDriver, link OwnedGRETunnel) (*LinuxNFTFence, error) {
	if !id.valid() || local.Namespace != id.Namespace || local.NodeID != id.NodeID ||
		local.Generation == uuid.Nil || driver == nil || link == nil {
		return nil, ErrNativeGREInvalid
	}
	return &LinuxNFTFence{local: local, id: id, driver: driver, link: link, now: time.Now}, nil
}

func (f *LinuxNFTFence) tablePrefix() string {
	sum := sha256.Sum256(f.id.StoreID[:])
	return nftNamePrefix + hex.EncodeToString(sum[:8]) + "_"
}

func (f *LinuxNFTFence) tableName(link uuid.UUID) string {
	return f.tablePrefix() + hex.EncodeToString(link[:])
}

func (f *LinuxNFTFence) tableMarker() string {
	return fmt.Sprintf("iceslab:nativegre:1/%s/%s/%d", f.id.StoreID, f.id.NodeID, f.id.Namespace)
}

func (f *LinuxNFTFence) validPlan(plan FencePlan) bool {
	owner, tunnel := plan.Owner, plan.Tunnel
	if !f.id.contains(owner.Slot) || !validRecord(owner.Slot, Record{Owner: owner, Phase: Preparing, ValidUntil: plan.ValidUntil}) ||
		owner.Side != plan.Side || !validGRETunnel(owner, tunnel) ||
		plan.TCPMSS != tunnel.MTU-40 || plan.Protocols != [3]uint8{6, 17, 1} ||
		len(plan.Policies) == 0 || len(plan.Policies) > nativeGREMaxPolicies ||
		plan.Side == EntrySide && plan.ExitUplink != 0 || plan.Side == ExitSide && plan.ExitUplink <= 0 {
		return false
	}
	inner := tunnel.LocalInner.Masked()
	for i, policy := range plan.Policies {
		if !nativeGREIPv4(policy.Source.Addr()) || policy.Source.Bits() < 8 ||
			policy.Source != policy.Source.Masked() || inner.Overlaps(policy.Source) ||
			policy.Source.Contains(tunnel.LocalOuter) || policy.Source.Contains(tunnel.RemoteOuter) {
			return false
		}
		if plan.Side == EntrySide && (policy.SNAT.IsValid() || policy.Origin.Source != policy.Source ||
			policy.Origin.Local && (policy.Origin.Interface != 0 || policy.Source.Bits() != 32) ||
			!policy.Origin.Local && policy.Origin.Interface <= 0) {
			return false
		}
		if plan.Side == ExitSide && (policy.Origin != (SelectorOrigin{}) || !nativeGREIPv4(policy.SNAT) ||
			policy.Source.Contains(policy.SNAT) || inner.Contains(policy.SNAT) || policy.SNAT == tunnel.RemoteOuter) {
			return false
		}
		for _, prior := range plan.Policies[:i] {
			if policy.Source.Overlaps(prior.Source) || policy.Source.Contains(prior.SNAT) ||
				prior.Source.Contains(policy.SNAT) || plan.Side == ExitSide && policy.SNAT == prior.SNAT {
				return false
			}
		}
	}
	return true
}

func cloneNFTPlan(plan FencePlan) FencePlan {
	plan.ValidUntil = plan.ValidUntil.UTC()
	plan.Policies = slices.Clone(plan.Policies)
	return plan
}

func sameNFTMaterial(a, b FencePlan) bool {
	a.Owner, b.Owner = Owner{}, Owner{}
	a.ValidUntil, b.ValidUntil = time.Time{}, time.Time{}
	return reflect.DeepEqual(a, b)
}

func nftPlansConflict(a, b FencePlan) bool {
	if a.Tunnel.Name == b.Tunnel.Name ||
		a.Tunnel.LocalOuter == b.Tunnel.LocalOuter && a.Tunnel.RemoteOuter == b.Tunnel.RemoteOuter && a.Tunnel.Key == b.Tunnel.Key ||
		a.Tunnel.LocalInner.Overlaps(b.Tunnel.LocalInner) {
		return true
	}
	for _, ap := range a.Policies {
		for _, bp := range b.Policies {
			if ap.Source.Overlaps(bp.Source) || ap.Source.Contains(bp.SNAT) || bp.Source.Contains(ap.SNAT) ||
				ap.SNAT.IsValid() && ap.SNAT == bp.SNAT {
				return true
			}
		}
	}
	return false
}

func (f *LinuxNFTFence) FenceClosed(ctx context.Context, plan FencePlan) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	plan = cloneNFTPlan(plan)
	now := f.now()
	if !f.validPlan(plan) || plan.Owner.Generation != f.local.Generation ||
		!now.Before(plan.ValidUntil) || plan.ValidUntil.Sub(now) > NativeGRELifetime {
		return ErrNativeGREInvalid
	}
	inventory, err := f.inventory(ctx)
	if err != nil {
		return err
	}
	target := f.tableName(plan.Owner.LinkID)
	var prior nftSnapshot
	for _, current := range inventory {
		if current.name == target {
			prior = current
		} else if nftPlansConflict(plan, current.capsule.Plan) {
			return ErrNativeGREConflict
		}
	}
	if prior.handle != 0 {
		old := prior.capsule
		switch {
		case old.Plan.Owner == plan.Owner && old.State == nftStaged && reflect.DeepEqual(old.Plan, plan):
			return nil
		case old.State == nftSpent && old.Plan.Owner.Revision < plan.Owner.Revision && sameNFTMaterial(old.Plan, plan):
		default:
			return ErrNativeGREConflict
		}
	}
	return f.replace(ctx, prior.handle, nftCapsule{Plan: plan, State: nftStaged}, 0)
}

func (f *LinuxNFTFence) OpenOwned(ctx context.Context, plan FencePlan) error {
	return f.openOwned(ctx, plan, nil)
}

// OpenProbed checks the exact staged objects inside the writer lock. The
// transaction addresses the old table by handle, not just by name.
func (f *LinuxNFTFence) OpenProbed(ctx context.Context, plan FencePlan, w ProbeWitness) error {
	if !w.valid() {
		return ErrNativeGREInvalid
	}
	return f.openOwned(ctx, plan, &w)
}

func (f *LinuxNFTFence) openOwned(ctx context.Context, plan FencePlan, w *ProbeWitness) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	plan = cloneNFTPlan(plan)
	if !f.validPlan(plan) || plan.Owner.Generation != f.local.Generation {
		return ErrNativeGREInvalid
	}
	current, err := f.lookup(ctx, plan.Owner.Slot)
	if err != nil {
		return err
	}
	if current.handle == 0 || !reflect.DeepEqual(plan, current.capsule.Plan) {
		return ErrNativeGREConflict
	}
	if w != nil && (current.capsule.State != nftStaged || current.lease || current.handle != w.TableHandle || !reflect.DeepEqual(current, f.receipts[plan.Owner.Slot])) {
		return ErrNativeGREConflict
	}
	if current.capsule.State == nftOpened {
		return f.checkOpen(ctx, current)
	}
	if current.capsule.State != nftStaged {
		return ErrNativeGREConflict
	}
	index, err := f.link(ctx, plan.Owner, plan.Tunnel)
	if err != nil || index <= 0 {
		return errors.Join(ErrNativeGREUnready, err)
	}
	if w != nil && index != w.InterfaceIndex {
		return ErrNativeGREConflict
	}
	if actual, err := f.driver.InterfaceIndex(ctx, plan.Tunnel.Name); err != nil || actual != index {
		return errors.Join(ErrNativeGREUnready, err)
	}
	cutoff := plan.ValidUntil.Truncate(time.Second)
	remaining := cutoff.Sub(f.now())
	if remaining <= nftCommitBudget || remaining > NativeGRELifetime {
		return ErrNativeGREUnready
	}
	cap := nftCapsule{Plan: plan, State: nftOpened, IfIndex: index, Cutoff: cutoff}
	applyCtx, cancel := context.WithTimeout(ctx, nftCommitBudget)
	defer cancel()
	return f.replace(applyCtx, current.handle, cap, (remaining - nftCommitBudget).Milliseconds())
}

func (f *LinuxNFTFence) CheckOpen(ctx context.Context, plan FencePlan) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	current, err := f.lookup(ctx, plan.Owner.Slot)
	if err != nil {
		return err
	}
	if current.handle == 0 || !reflect.DeepEqual(cloneNFTPlan(plan), current.capsule.Plan) {
		return ErrNativeGREConflict
	}
	return f.checkOpen(ctx, current)
}

func (f *LinuxNFTFence) checkOpen(ctx context.Context, current nftSnapshot) error {
	plan := current.capsule.Plan
	if current.capsule.State != nftOpened || !current.lease || !f.now().Before(current.capsule.Cutoff) {
		return ErrNativeGREUnready
	}
	// A matching live capsule does not establish that this writer opened it.
	if receipt, ok := f.receipts[plan.Owner.Slot]; !ok || !reflect.DeepEqual(receipt, current) {
		return ErrNativeGREConflict
	}
	index, err := f.link(ctx, plan.Owner, plan.Tunnel)
	if err != nil || index != current.capsule.IfIndex {
		return errors.Join(ErrNativeGREUnready, err)
	}
	return nil
}

func (f *LinuxNFTFence) CloseOwned(ctx context.Context, owner Owner) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	current, err := f.lookup(ctx, owner.Slot)
	if err != nil || current.handle == 0 {
		return err
	}
	prior := current.capsule.Plan.Owner
	if prior != owner {
		if prior.Revision > owner.Revision {
			return nil
		}
		return ErrNativeGREConflict
	}
	return f.close(ctx, current)
}

func (f *LinuxNFTFence) FenceForRecovery(ctx context.Context, local Endpoint, id JournalIdentity) error {
	if local != f.local || id != f.id {
		return ErrNativeGREInvalid
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	inventory, err := f.inventory(ctx)
	// A collision blocks startup, but must not prevent us from closing other
	// verified tables of this installation.
	for _, current := range inventory {
		err = errors.Join(err, f.close(ctx, current))
	}
	return err
}

func (f *LinuxNFTFence) close(ctx context.Context, current nftSnapshot) error {
	if current.capsule.State == nftSpent {
		return nil
	}
	return f.replace(ctx, current.handle, nftCapsule{Plan: current.capsule.Plan, State: nftSpent}, 0)
}

// LinuxNFTCommand runs a fixed binary, without a shell. It rechecks the
// calling thread's network namespace before each command and interface read.
type LinuxNFTCommand struct {
	binary    string
	namespace uint64
}

func NewLinuxNFTCommand(binary string, namespace uint64) (*LinuxNFTCommand, error) {
	if namespace == 0 || !filepath.IsAbs(binary) || filepath.Clean(binary) != binary {
		return nil, ErrNativeGREInvalid
	}
	info, err := os.Lstat(binary)
	if err != nil || !trustedNFTExecutable(info) {
		return nil, ErrNFTFence
	}
	return &LinuxNFTCommand{binary: binary, namespace: namespace}, nil
}

func trustedNFTExecutable(info os.FileInfo) bool {
	owner, ok := info.Sys().(*syscall.Stat_t)
	return ok && owner != nil && owner.Uid == 0 && info.Mode().IsRegular() && info.Mode().Perm()&0o111 != 0 && info.Mode().Perm()&0o022 == 0
}

func (n *LinuxNFTCommand) lockedThread() (func(), error) {
	return lockLinuxNetworkNamespace(n.namespace)
}

type nftOutput struct{ bytes.Buffer }

func (b *nftOutput) Write(p []byte) (int, error) {
	if len(p) > maxNFTOutput-b.Len() {
		return 0, ErrNFTFence
	}
	return b.Buffer.Write(p)
}

func (n *LinuxNFTCommand) run(ctx context.Context, input []byte, args ...string) ([]byte, error) {
	unlock, err := n.lockedThread()
	if err != nil {
		return nil, err
	}
	defer unlock()
	cmd := exec.CommandContext(ctx, n.binary, args...)
	cmd.Env = []string{"LC_ALL=C", "TZ=UTC"}
	cmd.Stdin = bytes.NewReader(input)
	out := new(nftOutput)
	cmd.Stdout, cmd.Stderr = out, io.Discard
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrNFTFence, err)
	}
	return out.Bytes(), nil
}

func (n *LinuxNFTCommand) Tables(ctx context.Context) ([]byte, error) {
	return n.run(ctx, nil, "-j", "-a", "-nn", "list", "tables")
}

func (n *LinuxNFTCommand) Table(ctx context.Context, table string) ([]byte, error) {
	if !validNFTTableName(table) {
		return nil, ErrNativeGREInvalid
	}
	return n.run(ctx, nil, "-j", "-a", "-nn", "list", "table", "inet", table)
}

func validNFTTableName(table string) bool {
	suffix, prefixed := strings.CutPrefix(table, nftNamePrefix)
	scope, link, separated := strings.Cut(suffix, "_")
	return prefixed && separated && canonicalNFTHex(scope, 8) && canonicalNFTHex(link, 16)
}

func canonicalNFTHex(input string, size int) bool {
	if len(input) != 2*size {
		return false
	}
	value, err := hex.DecodeString(input)
	return err == nil && hex.EncodeToString(value) == input
}

func (n *LinuxNFTCommand) Apply(ctx context.Context, transaction []byte) error {
	_, err := n.run(ctx, transaction, "-f", "-")
	return err
}

func (n *LinuxNFTCommand) InterfaceIndex(ctx context.Context, name string) (int, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	if index, err := strconv.Atoi(name); err == nil && index > 0 {
		return index, nil
	}
	unlock, err := n.lockedThread()
	if err != nil {
		return 0, err
	}
	defer unlock()
	iface, err := net.InterfaceByName(name)
	if err != nil {
		return 0, err
	}
	return iface.Index, nil
}
