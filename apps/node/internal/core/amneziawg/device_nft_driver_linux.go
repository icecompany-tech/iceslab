//go:build linux

package amneziawg

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"strings"
	"sync"
	"syscall"
	"time"
)

const fenceNFT = "/usr/sbin/nft"

// NFTDeviceFence owns one table in one network namespace. Callers must
// exclusively manage the link and keep traffic in the software datapath.
// No table is adopted by name. Closing the driver never removes a guard.
type NFTDeviceFence struct {
	mu                            sync.Mutex
	name, namespace, table, owner string
	binary                        *os.File
	index, watcher                int
	lost, sealed                  bool
	beforeLink                    bool
	closeErr                      error
	peers                         []nftPeer
	publishing                    *nftUpdate
	pendingLimits                 string // owner-checked deletion of unpublished timers only
}

type nftPeer struct {
	DeviceFenceLease
	key string
}

func nftToken() string {
	var x [12]byte
	rand.Read(x[:])
	return fmt.Sprintf("v%x", x)
}

// NewNFTDeviceFence installs the empty allowlist before enrollment. A
// pre-existing table, including one left by another process, is a refusal.
// The trusted launcher verifies root ownership before entering the user
// namespace and supplies the SHA-256 of that exact executable.
func NewNFTDeviceFence(ctx context.Context, name, trustedDigest string) (*NFTDeviceFence, error) {
	return openNFTDeviceFence(ctx, name, trustedDigest, nil)
}

// StartNFTDeviceFence protects a new interface before the trusted launcher
// creates it. The callback MUST create the link directly with the requested
// name and exclusively manage it. Never use a temporary name or rename:
// the pre-start drop applies only to the requested name. Netlink history
// can reject a bad launch, but cannot protect packets on another name.
// No grants are possible until both the name and kernel index are guarded.
// A failed launch leaves the drop rules in place for operator inspection.
func StartNFTDeviceFence(ctx context.Context, name, trustedDigest string, bringUp func(context.Context) error) (*NFTDeviceFence, error) {
	if bringUp == nil {
		return nil, errDeviceFence
	}
	return openNFTDeviceFence(ctx, name, trustedDigest, bringUp)
}

func openNFTDeviceFence(ctx context.Context, name, trustedDigest string, bringUp func(context.Context) error) (*NFTDeviceFence, error) {
	if ctx.Err() != nil || os.Geteuid() != 0 || (name != "awg0" && name != V3Interface) {
		return nil, errDeviceFence
	}
	ns, err := os.Readlink("/proc/thread-self/ns/net")
	if err != nil || ns == "" {
		return nil, errDeviceFence
	}
	bin, err := os.Open(fenceNFT)
	if err != nil {
		return nil, errDeviceFence
	}
	keep := false
	defer func() {
		if !keep {
			_ = bin.Close()
		}
	}()
	st, err := bin.Stat()
	if err != nil || !st.Mode().IsRegular() || st.Mode().Perm()&0022 != 0 || st.Size() <= 0 || st.Size() > 32<<20 {
		return nil, errDeviceFence
	}
	info, err := os.Lstat(fenceNFT)
	if err != nil || !os.SameFile(info, st) || !info.Mode().IsRegular() {
		return nil, errDeviceFence
	}
	hash := sha256.New()
	if _, err := io.Copy(hash, bin); err != nil || fmt.Sprintf("%x", hash.Sum(nil)) != trustedDigest {
		return nil, errDeviceFence
	}
	fd, err := syscall.Socket(syscall.AF_NETLINK, syscall.SOCK_RAW|syscall.SOCK_CLOEXEC|syscall.SOCK_NONBLOCK, syscall.NETLINK_ROUTE)
	if err != nil {
		return nil, errDeviceFence
	}
	defer func() {
		if !keep {
			_ = syscall.Close(fd)
		}
	}()
	const linkGroup = 1 // RTMGRP_LINK
	if syscall.Bind(fd, &syscall.SockaddrNetlink{Family: syscall.AF_NETLINK, Groups: linkGroup}) != nil {
		return nil, errDeviceFence
	}
	d := &NFTDeviceFence{name: name, namespace: ns, table: "iceslab_" + name + "_devices", owner: nftToken(), watcher: fd, binary: bin}
	if bringUp != nil {
		links, err := net.Interfaces()
		if err != nil {
			return nil, errDeviceFence
		}
		for _, link := range links {
			if link.Name == name {
				return nil, errDeviceFence
			}
		}
		d.beforeLink = true
		if d.create(ctx) != nil || d.readBack(ctx, []DeviceFenceLease{}) != nil || ctx.Err() != nil {
			return nil, errDeviceFence
		}
		if err := bringUp(ctx); err != nil {
			return nil, err
		}
		if d.readBack(ctx, []DeviceFenceLease{}) != nil {
			return nil, errDeviceFence
		}
	}
	link, err := net.InterfaceByName(name)
	if err != nil || link.Index <= 0 {
		return nil, errDeviceFence
	}
	d.index, d.beforeLink = link.Index, false
	if bringUp != nil && !d.continuous(true) {
		return nil, errDeviceFence
	}
	if !d.valid(ctx, name) {
		return nil, errDeviceFence
	}
	if bringUp != nil {
		// Replace both hooks in one transaction after proving ownership.
		var batch strings.Builder
		d.begin(&batch)
		d.guards(&batch, nil)
		if d.commit(ctx, &batch) != nil {
			return nil, errDeviceFence
		}
	} else if d.create(ctx) != nil {
		return nil, errDeviceFence
	}
	if d.readBack(ctx, []DeviceFenceLease{}) != nil {
		return nil, errDeviceFence
	}
	keep = true
	return d, nil
}

func (d *NFTDeviceFence) Close() error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.owner == "" || d.watcher < 0 {
		return d.closeErr
	}
	defer func() { _ = syscall.Close(d.watcher); d.watcher = -1; _ = d.binary.Close() }()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	// The last commit may have succeeded without returning a reply.
	// An empty cache alone is never evidence that the link is closed.
	if !d.sealed && len(d.peers) == 0 && d.readBack(ctx, []DeviceFenceLease{}) == nil {
		return nil
	}
	d.closeErr = d.seal(ctx, d.name)
	return d.closeErr
}

// Watch deletion as well as checking the current name and index. A missed
// notification, socket overrun or unexpected sender invalidates ownership.
func (d *NFTDeviceFence) continuous(requireCreation bool) bool {
	seen := false
	var b [32768]byte
	for i := 0; i < 64; i++ {
		n, _, flags, from, err := syscall.Recvmsg(d.watcher, b[:], nil, syscall.MSG_DONTWAIT)
		if err == syscall.EAGAIN {
			return !requireCreation || seen
		}
		src, ok := from.(*syscall.SockaddrNetlink)
		if err != nil || !ok || src.Pid != 0 || n == 0 || flags&syscall.MSG_TRUNC != 0 {
			return false
		}
		messages, err := syscall.ParseNetlinkMessage(b[:n])
		if err != nil || len(messages) == 0 {
			return false
		}
		for _, m := range messages {
			if (m.Header.Type != syscall.RTM_NEWLINK && m.Header.Type != syscall.RTM_DELLINK) || len(m.Data) < syscall.SizeofIfInfomsg {
				return false
			}
			sameIndex := int(binary.NativeEndian.Uint32(m.Data[4:8])) == d.index
			attrs, err := syscall.ParseNetlinkRouteAttr(&m)
			if err != nil {
				return false
			}
			// A rename can keep the index and a substitution can keep
			// the name. Both halves of the identity must agree throughout.
			hasName := false
			for _, a := range attrs {
				if a.Attr.Type != syscall.IFLA_IFNAME {
					continue
				}
				hasName = true
				sameName := string(bytes.TrimRight(a.Value, "\x00")) == d.name
				if sameName != sameIndex {
					return false
				}
			}
			if sameIndex {
				if !hasName || m.Header.Type == syscall.RTM_DELLINK {
					return false
				}
				seen = true
			}
		}
	}
	return false
}

func (d *NFTDeviceFence) valid(ctx context.Context, name string) bool {
	if ctx.Err() != nil || d.owner == "" || d.lost || d.watcher < 0 || d.name != name {
		return false
	}
	ns, err := os.Readlink("/proc/thread-self/ns/net")
	if err != nil || ns != d.namespace {
		return false
	}
	if d.beforeLink {
		return d.index == 0 && len(d.peers) == 0 && !d.sealed
	}
	iface, err := net.InterfaceByName(name)
	if err != nil || iface.Index != d.index || !d.continuous(false) {
		d.lost = true
		return false
	}
	return true
}

func (d *NFTDeviceFence) nft(ctx context.Context, batch string, args ...string) ([]byte, error) {
	if !d.valid(ctx, d.name) {
		return nil, errDeviceFence
	}
	info, err := d.binary.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0022 != 0 {
		return nil, errDeviceFence
	}
	call, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	cmd := exec.CommandContext(call, "/proc/self/fd/3", args...)
	cmd.ExtraFiles = []*os.File{d.binary}
	cmd.Env = []string{"TZ=UTC", "LC_ALL=C"}
	cmd.Stdin = strings.NewReader(batch)
	out, err := cmd.Output()
	if err != nil || call.Err() != nil || !d.valid(ctx, d.name) {
		return nil, errDeviceFence
	}
	return out, nil
}

func (d *NFTDeviceFence) commit(ctx context.Context, buf *strings.Builder) error {
	_, err := d.nft(ctx, buf.String(), "-f", "-")
	return err
}

func (d *NFTDeviceFence) create(ctx context.Context) error {
	var b strings.Builder
	fmt.Fprintf(&b, "create table inet %s { comment %q; }\ncreate chain inet %s %s\n", d.table, d.owner, d.table, d.owner)
	for _, s := range nftDirections {
		fmt.Fprintf(&b, "add chain inet %s guard_%s { type filter hook %s priority %d; policy accept; }\n", d.table, s.index, s.hook, s.priority)
	}
	d.guards(&b, nil)
	return d.commit(ctx, &b)
}

// Seal through a separate, drop-only table. This remains possible when
// the original table was changed or a transaction result was lost.
func (d *NFTDeviceFence) DenyAll(ctx context.Context, name string) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.seal(ctx, name)
}

func (d *NFTDeviceFence) seal(ctx context.Context, name string) error {
	if !d.valid(ctx, name) {
		return errDeviceFence
	}
	// Sealed inhibits future grants, even if creating the emergency table
	// failed. Only a fresh kernel read proves that the close succeeded.
	if d.sealed && d.readBack(ctx, []DeviceFenceLease{}) == nil {
		return nil
	}
	d.sealed = true
	d.publishing = nil
	d.pendingLimits = ""
	d.owner = nftToken()
	d.table = "iceslab_" + name + "_deny_" + d.owner
	d.peers = nil
	if d.create(ctx) != nil {
		return errDeviceFence
	}
	return d.readBack(ctx, []DeviceFenceLease{})
}

// Readiness is stricter than a successful deny/cleanup check: a retained
// ruleset on a down link cannot be used to enroll an active binding.
func (d *NFTDeviceFence) readyLink(ctx context.Context, name string) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.beforeLink || d.sealed || d.publishing != nil || d.index <= 0 {
		return false
	}
	link, err := net.InterfaceByIndex(d.index)
	return err == nil && link.Name == name && link.Flags&net.FlagUp != 0 && d.valid(ctx, name)
}

func (d *NFTDeviceFence) Check(ctx context.Context, name string, leases []DeviceFenceLease) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if !d.valid(ctx, name) || leases == nil || len(leases) > 256 || d.sealed && len(leases) > 0 || d.publishing != nil {
		return errDeviceFence
	}
	return d.readBack(ctx, leases)
}

func (d *NFTDeviceFence) Replace(ctx context.Context, name string, leases []DeviceFenceLease) error {
	return d.apply(ctx, name, leases, time.Time{})
}

func (d *NFTDeviceFence) Renew(ctx context.Context, name string, leases []DeviceFenceLease, before time.Time) error {
	if before.IsZero() {
		return errDeviceFence
	}
	return d.apply(ctx, name, leases, before)
}

func (d *NFTDeviceFence) apply(ctx context.Context, name string, leases []DeviceFenceLease, before time.Time) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if !d.valid(ctx, name) || d.sealed {
		return errDeviceFence
	}
	plan, err := planNFTUpdate(d.peers, leases, before, time.Now())
	if err != nil {
		return err
	}
	if d.publishing != nil {
		if !before.IsZero() || len(plan.added) != 0 {
			return errDeviceFence
		}
		plan, err = d.recoverPublication(ctx, leases, plan)
		if err != nil {
			return errDeviceFence
		}
		d.publishing = nil
	} else {
		d.discardPending(ctx)
		if d.readPrior(ctx, plan, false) != nil {
			return errDeviceFence
		}
	}
	d.pendingLimits = ""
	return d.install(ctx, plan)
}
