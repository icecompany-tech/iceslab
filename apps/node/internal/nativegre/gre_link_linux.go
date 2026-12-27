package nativegre

import (
	"bufio"
	"compress/gzip"
	"context"
	"errors"
	"os"
	"strings"
	"syscall"
	"time"

	"github.com/google/uuid"
)

type GRELinkAction uint8

const (
	GREPrepareLink GRELinkAction = iota + 1
	GRERemoveLink
)

// GRELinkAuthority grants an exclusive mutation window in the dedicated,
// pinned namespace. The caller must prove the exact owner and closed packet
// fence, exclude other link/address writers, and before removal prove that
// external dependencies have been withdrawn. The lease covers all reads
// and writes until release. An ordinary per-process mutex is insufficient.
// Linux's ifindex-based link/address mutations have no owner compare-and-swap.
type GRELinkAuthority func(context.Context, Endpoint, JournalIdentity, Owner, Tunnel, GRELinkAction) (release func(), err error)

// LinuxGRELink handles only the owned GRE device and its single IPv4 /31.
// The eventual NetlinkBackend must durably retain Tunnel with Owner, and
// validate the observation token and route/rule ownership independently.
type LinuxGRELink struct {
	local     Endpoint
	id        JournalIdentity
	authority GRELinkAuthority
	open      func(context.Context, uint64) (greLinkMutation, error)
	available func() bool
}

type greLinkMutation interface {
	greLinkReader
	ipv6Present(context.Context, int) (bool, error)
	create(context.Context, Tunnel, string) error
	setOwnerAlias(context.Context, int, string) error
	disableIPv6Autogen(context.Context, int) error
	addInner(context.Context, int, Tunnel) error
	setUp(context.Context, int) error
	remove(context.Context, int) error
	close()
}

func NewLinuxGRELink(local Endpoint, id JournalIdentity, authority GRELinkAuthority) (*LinuxGRELink, error) {
	if !id.valid() || local.Namespace != id.Namespace || local.NodeID != id.NodeID ||
		local.Generation == uuid.Nil || authority == nil {
		return nil, ErrNativeGREInvalid
	}
	return &LinuxGRELink{local: local, id: id, authority: authority,
		open: func(ctx context.Context, ns uint64) (greLinkMutation, error) {
			return openGRENetlink(ctx, ns)
		}, available: greAlreadyAvailable}, nil
}

// PrepareOwnedLink exclusively creates a down device and verifies its alias
// before adding the planned address or bringing it up. If Linux ignores the
// creation-time alias, only the same successful create under the authority
// lease may tag the still-down, empty device. An unmarked link encountered
// on a later attempt is a conflict.
func (b *LinuxGRELink) PrepareOwnedLink(ctx context.Context, owner Owner, tunnel Tunnel) (int, error) {
	return b.prepareLinkChecked(ctx, owner, tunnel, nil)
}

// Check the actual creation decision under the same link authority lease
// as the write. Existing links use their own settings, never the defaults.
func (b *LinuxGRELink) prepareLinkChecked(ctx context.Context, owner Owner, tunnel Tunnel, guard func(context.Context, int) error) (int, error) {
	if owner.Generation != b.local.Generation {
		return 0, ErrNativeGREConflict
	}
	return b.withLink(ctx, owner, tunnel, GREPrepareLink, func(ctx context.Context, r greLinkMutation, alias string) (int, error) {
		return b.prepare(ctx, r, tunnel, alias, guard)
	})
}

// RemoveOwnedLink also accepts prior generations under cleanup authority.
// It requires the exact original drawing. Removing an exclusively owned
// device removes its one checked /31 with it.
func (b *LinuxGRELink) RemoveOwnedLink(ctx context.Context, owner Owner, tunnel Tunnel) error {
	_, err := b.withLink(ctx, owner, tunnel, GRERemoveLink, func(ctx context.Context, r greLinkMutation, alias string) (int, error) {
		link, err := r.link(ctx, tunnel.Name, 0)
		if missingGRELink(err) {
			return 0, nil
		}
		if err != nil {
			return 0, err
		}
		if _, err := inspectGRELink(ctx, r, link, tunnel, alias); err != nil {
			return 0, err
		}
		if _, err := confirmGRELinkIndex(ctx, r, link.index, tunnel, alias); err != nil {
			return 0, err
		}
		writeErr := r.remove(ctx, link.index)
		_, readErr := r.link(ctx, tunnel.Name, 0)
		if missingGRELink(readErr) {
			return 0, nil
		}
		return 0, errors.Join(writeErr, readErr, greConflict("owned GRE removal unconfirmed"))
	})
	return err
}

func (b *LinuxGRELink) withLink(ctx context.Context, owner Owner, tunnel Tunnel, action GRELinkAction,
	run func(context.Context, greLinkMutation, string) (int, error),
) (int, error) {
	alias, err := GRETunnelAlias(b.id, owner, tunnel)
	if err != nil {
		return 0, err
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	release, err := b.authority(ctx, b.local, b.id, owner, tunnel, action)
	if err != nil {
		return 0, err
	}
	if release == nil {
		return 0, ErrNativeGREUnready
	}
	defer release()
	r, err := b.open(ctx, b.local.Namespace)
	if err != nil {
		return 0, err
	}
	defer r.close()
	return run(ctx, r, alias)
}

func (b *LinuxGRELink) prepare(ctx context.Context, r greLinkMutation, tunnel Tunnel, alias string, guard func(context.Context, int) error) (int, error) {
	link, err := r.link(ctx, tunnel.Name, 0)
	switch {
	case missingGRELink(err):
		if !b.available() {
			return 0, ErrNativeGREUnready
		}
		if err := checkGREUnderlay(ctx, r, tunnel); err != nil {
			return 0, err
		}
		if guard != nil {
			if err := guard(ctx, 0); err != nil {
				return 0, err
			}
		}
		if err := r.create(ctx, tunnel, alias); err != nil {
			return 0, err
		}
		link, err = finishCreatedGRELink(ctx, r, tunnel, alias)
	case err == nil:
		if err := checkGRELinkMaterial(link, tunnel, alias); err != nil {
			return 0, err
		}
		if err := checkGREUnderlay(ctx, r, tunnel); err != nil {
			return 0, err
		}
		if guard != nil {
			if err := guard(ctx, link.index); err != nil {
				return 0, err
			}
		}
	}
	if err != nil {
		return 0, err
	}
	hasInner, err := inspectGRELink(ctx, r, link, tunnel, alias)
	if err != nil {
		return 0, err
	}
	link, err = prepareGREAddrGen(ctx, r, link, tunnel, alias)
	if err != nil {
		return 0, err
	}
	if !hasInner {
		if link.flags&syscall.IFF_UP != 0 {
			return 0, greConflict("GRE device is up before address preparation")
		}
		current, err := confirmGRELinkIndex(ctx, r, link.index, tunnel, alias)
		if err != nil {
			return 0, err
		}
		if current.flags&syscall.IFF_UP != 0 || !greIPv6AutogenOff(current) {
			return 0, greConflict("GRE link changed before address preparation")
		}
		if err := r.addInner(ctx, link.index, tunnel); err != nil {
			return 0, err
		}
		configured, err := inspectGRELink(ctx, r, current, tunnel, alias)
		if err != nil {
			return 0, err
		}
		if !configured {
			return 0, greConflict("GRE address creation is unconfirmed")
		}
	}
	current, err := confirmGRELinkIndex(ctx, r, link.index, tunnel, alias)
	if err != nil {
		return 0, err
	}
	if current.flags&syscall.IFF_UP == 0 {
		if err := r.setUp(ctx, current.index); err != nil {
			return 0, err
		}
	}
	index, err := verifyGRETunnel(ctx, r, tunnel, alias)
	if err != nil {
		return 0, err
	}
	if index != link.index {
		return 0, greConflict("GRE ifindex changed during preparation")
	}
	ipv6, err := r.ipv6Present(ctx, index)
	if err != nil {
		return 0, err
	}
	if ipv6 {
		return 0, greConflict("unexpected IPv6 on owned GRE link")
	}
	return index, nil
}

// Called only after the exclusive creation ACK, inside the same lease that
// observed absence and sent that request.
func finishCreatedGRELink(ctx context.Context, r greLinkMutation, tunnel Tunnel, alias string) (greLinkSnapshot, error) {
	link, err := r.link(ctx, tunnel.Name, 0)
	if err != nil {
		return greLinkSnapshot{}, err
	}
	if err := checkFreshGRELink(link, tunnel); err != nil {
		return greLinkSnapshot{}, err
	}
	if !emptyGREOwnerMarker(link) {
		return link, checkGREOwnerMarker(link, alias)
	}
	current, err := r.link(ctx, "", link.index)
	if err != nil {
		return greLinkSnapshot{}, err
	}
	if current.index != link.index {
		return greLinkSnapshot{}, greConflict("new GRE link ifindex changed before ownership marking")
	}
	if err := checkFreshGRELink(current, tunnel); err != nil {
		return greLinkSnapshot{}, err
	}
	if !emptyGREOwnerMarker(current) {
		return greLinkSnapshot{}, greConflict("new GRE link owner marker appeared before ownership marking")
	}
	addresses, err := r.addresses(ctx, current.index)
	if err != nil {
		return greLinkSnapshot{}, err
	}
	ipv6, err := r.ipv6Present(ctx, current.index)
	if err != nil {
		return greLinkSnapshot{}, err
	}
	if len(addresses) != 0 || ipv6 {
		return greLinkSnapshot{}, greConflict("new GRE link has unexpected addresses before ownership marking")
	}
	if err := r.setOwnerAlias(ctx, current.index, alias); err != nil {
		return greLinkSnapshot{}, err
	}
	return confirmGRELinkIndex(ctx, r, current.index, tunnel, alias)
}

func checkFreshGRELink(link greLinkSnapshot, tunnel Tunnel) error {
	if err := checkGRELinkIdentity(link, tunnel); err != nil {
		return err
	}
	if link.flags&syscall.IFF_UP != 0 {
		return greConflict("new GRE link is up before ownership marking")
	}
	return checkGRELinkConfiguration(link, tunnel, false)
}

func prepareGREAddrGen(ctx context.Context, r greLinkMutation, link greLinkSnapshot, tunnel Tunnel, alias string) (greLinkSnapshot, error) {
	if greIPv6AutogenOff(link) {
		return link, nil
	}
	current, err := confirmGRELinkIndex(ctx, r, link.index, tunnel, alias)
	if err != nil {
		return greLinkSnapshot{}, err
	}
	if current.flags&syscall.IFF_UP != 0 {
		return greLinkSnapshot{}, greConflict("GRE IPv6 autogeneration is unconfirmed on an up device")
	}
	if err := r.disableIPv6Autogen(ctx, current.index); err != nil {
		return greLinkSnapshot{}, err
	}
	current, err = confirmGRELinkIndex(ctx, r, current.index, tunnel, alias)
	if err != nil {
		return greLinkSnapshot{}, err
	}
	if !greIPv6AutogenOff(current) {
		return greLinkSnapshot{}, greConflict("GRE IPv6 autogeneration is unconfirmed")
	}
	return current, nil
}

func checkGRELinkMaterial(link greLinkSnapshot, tunnel Tunnel, alias string) error {
	return checkGRELinkProjection(link, tunnel, alias, false)
}

func inspectGRELink(ctx context.Context, r greLinkMutation, link greLinkSnapshot, tunnel Tunnel, alias string) (bool, error) {
	if err := checkGRELinkMaterial(link, tunnel, alias); err != nil {
		return false, err
	}
	addresses, err := r.addresses(ctx, link.index)
	if err != nil {
		return false, err
	}
	ipv6, err := r.ipv6Present(ctx, link.index)
	if err != nil {
		return false, err
	}
	if ipv6 || len(addresses) > 1 {
		return false, greConflict("foreign address on GRE link")
	}
	if len(addresses) == 0 {
		return false, nil
	}
	addr := addresses[0]
	if addr.local != tunnel.LocalInner.Addr() || addr.peer != addr.local || addr.scope != syscall.RT_SCOPE_UNIVERSE ||
		addr.prefix != 31 || addr.flags != ifaPermanent|ifaNoPrefixRoute {
		return false, greConflict("foreign or unsupported IPv4 address on GRE link")
	}
	return true, nil
}

func confirmGRELinkIndex(ctx context.Context, r greLinkMutation, index int, tunnel Tunnel, alias string) (greLinkSnapshot, error) {
	current, err := r.link(ctx, "", index)
	if err != nil {
		return greLinkSnapshot{}, err
	}
	if current.index != index {
		return greLinkSnapshot{}, greConflict("GRE ifindex changed")
	}
	if err := checkGRELinkMaterial(current, tunnel, alias); err != nil {
		return greLinkSnapshot{}, err
	}
	return current, nil
}

func missingGRELink(err error) bool {
	return errors.Is(err, syscall.ENODEV) || errors.Is(err, syscall.ENOENT) || errors.Is(err, syscall.ESRCH)
}

func greAlreadyAvailable() bool {
	if state, err := os.ReadFile("/sys/module/ip_gre/initstate"); err == nil && strings.TrimSpace(string(state)) == "live" {
		return true
	}
	file, err := os.Open("/proc/config.gz")
	if err != nil {
		return false
	}
	defer func() { _ = file.Close() }()
	reader, err := gzip.NewReader(file)
	if err != nil {
		return false
	}
	defer func() { _ = reader.Close() }()
	lines := bufio.NewScanner(reader)
	for lines.Scan() {
		if lines.Text() == "CONFIG_NET_IPGRE=y" {
			return true
		}
	}
	return false
}
