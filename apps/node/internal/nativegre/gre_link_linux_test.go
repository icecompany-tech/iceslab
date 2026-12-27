package nativegre

import (
	"context"
	"encoding/binary"
	"errors"
	"slices"
	"syscall"
	"testing"
)

type greMutationFixture struct {
	*greOwnerFixture
	t               *testing.T
	held            bool
	block           bool
	openCount       int
	current         *greLinkSnapshot
	ipv4            []greAddress
	ipv6            bool
	writes          []string
	fail            map[string]error
	readsFail       error
	omitCreateAlias bool
	dropAliasWrite  bool
	afterCreate     func(*greMutationFixture)
	atIndexRead     func(*greMutationFixture)
}

func newGRELinkFixture(t *testing.T) (*LinuxGRELink, *greMutationFixture, Owner, Tunnel) {
	t.Helper()
	local, id, owner, tunnel := ownerFixture(t)
	f := &greMutationFixture{t: t, greOwnerFixture: newGREOwnerFixture(t), fail: make(map[string]error)}
	backend, err := NewLinuxGRELink(local, id, func(_ context.Context, end Endpoint, journal JournalIdentity, checked Owner, spec Tunnel, _ GRELinkAction) (func(), error) {
		if f.block {
			return nil, ErrNativeGREUnready
		}
		if f.held || end != local || journal != id || checked.Slot != owner.Slot || spec != tunnel {
			t.Fatal("unexpected mutation authority scope")
		}
		f.held = true
		return func() { f.held = false }, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	backend.open = func(_ context.Context, ns uint64) (greLinkMutation, error) {
		if !f.held || ns != local.Namespace {
			t.Fatal("socket opened without the pinned authority")
		}
		f.openCount++
		return f, nil
	}
	backend.available = func() bool { return true }
	return backend, f, owner, tunnel
}

func (f *greMutationFixture) link(_ context.Context, name string, index int) (greLinkSnapshot, error) {
	if f.readsFail != nil {
		return greLinkSnapshot{}, f.readsFail
	}
	if name == "" && index == f.drawing.UnderlayIndex {
		return f.parent, nil
	}
	if f.current == nil {
		return greLinkSnapshot{}, syscall.ENODEV
	}
	if name == f.drawing.Name || name == "" && index == f.current.index {
		if name == "" && f.atIndexRead != nil {
			edit := f.atIndexRead
			f.atIndexRead = nil
			edit(f)
		}
		return *f.current, nil
	}
	return greLinkSnapshot{}, ErrNativeGREInvalid
}

func (f *greMutationFixture) addresses(_ context.Context, index int) ([]greAddress, error) {
	if index == f.drawing.UnderlayIndex {
		return f.outer, nil
	}
	f.requireIndex(index)
	return f.ipv4, nil
}

func (f *greMutationFixture) ipv6Present(_ context.Context, index int) (bool, error) {
	f.requireIndex(index)
	return f.ipv6, nil
}

func (f *greMutationFixture) create(_ context.Context, tunnel Tunnel, alias string) error {
	if !f.held || f.current != nil || tunnel != f.drawing || alias != f.alias {
		f.t.Fatal("invalid creation or ownership")
	}
	f.writes = append(f.writes, "create")
	if !errors.Is(f.fail["create"], syscall.EEXIST) {
		link := f.first
		link.flags &^= syscall.IFF_UP
		f.current = &link
		if f.omitCreateAlias {
			delete(f.current.attrs, syscall.IFLA_IFALIAS)
		}
		if f.afterCreate != nil {
			f.afterCreate(f)
		}
	}
	return f.fail["create"]
}

func (f *greMutationFixture) setOwnerAlias(_ context.Context, index int, alias string) error {
	f.requireIndex(index)
	if alias != f.alias || !emptyGREOwnerMarker(*f.current) || f.current.flags&syscall.IFF_UP != 0 ||
		len(f.ipv4) != 0 || f.ipv6 {
		f.t.Fatal("attempted to mark a foreign or active device")
	}
	f.writes = append(f.writes, "mark-owner")
	if !f.dropAliasWrite {
		f.current.attrs[syscall.IFLA_IFALIAS] = nlText(alias)
	}
	return f.fail["mark-owner"]
}

func (f *greMutationFixture) disableIPv6Autogen(_ context.Context, index int) error {
	f.requireIndex(index)
	if f.current.flags&syscall.IFF_UP != 0 {
		f.t.Fatal("changed autogeneration on an up device")
	}
	f.writes = append(f.writes, "addrgen-off")
	ipv6 := putGREAttr(nil, iflaInet6AddrGenMode, []byte{inet6AddrGenNone})
	f.current.attrs[iflaAFSpec] = putGREAttr(nil, syscall.AF_INET6, ipv6)
	return f.fail["addrgen-off"]
}

func (f *greMutationFixture) addInner(_ context.Context, index int, tunnel Tunnel) error {
	f.requireIndex(index)
	if len(f.ipv4) != 0 || f.current.flags&syscall.IFF_UP != 0 || !greIPv6AutogenOff(*f.current) || tunnel != f.drawing {
		f.t.Fatal("address prepared without a closed, empty and scoped link")
	}
	f.writes = append(f.writes, "address")
	f.ipv4 = slices.Clone(f.inner)
	return f.fail["address"]
}

func (f *greMutationFixture) setUp(_ context.Context, index int) error {
	f.requireIndex(index)
	if len(f.ipv4) != 1 {
		f.t.Fatal("set UP before a verified inner address")
	}
	f.writes = append(f.writes, "up")
	f.current.flags |= syscall.IFF_UP
	return f.fail["up"]
}

func (f *greMutationFixture) remove(_ context.Context, index int) error {
	f.requireIndex(index)
	f.writes = append(f.writes, "remove")
	if !errors.Is(f.fail["remove"], syscall.EPERM) {
		f.current, f.ipv4 = nil, nil
	}
	return f.fail["remove"]
}

func (f *greMutationFixture) requireIndex(index int) {
	f.t.Helper()
	if !f.held || f.current == nil || f.current.index != index {
		f.t.Fatal("operation on the wrong ifindex or without scope")
	}
}

func (f *greMutationFixture) close() {
	if !f.held {
		f.t.Fatal("released scope before closing socket")
	}
}

func TestGRELinkLifecycle(t *testing.T) {
	backend, f, owner, tunnel := newGRELinkFixture(t)
	index, err := backend.PrepareOwnedLink(t.Context(), owner, tunnel)
	if err != nil || index != f.first.index || !slices.Equal(f.writes, []string{"create", "addrgen-off", "address", "up"}) || f.held {
		t.Fatalf("prepare = %d, %v, writes %v", index, err, f.writes)
	}
	if index, err := backend.PrepareOwnedLink(t.Context(), owner, tunnel); err != nil || index != f.first.index || len(f.writes) != 4 {
		t.Fatalf("repeat mutated the device: %d, %v, %v", index, err, f.writes)
	}
	if err := backend.RemoveOwnedLink(t.Context(), owner, tunnel); err != nil || f.current != nil || len(f.ipv4) != 0 {
		t.Fatalf("cleanup did not remove only the owned link and /31: %v", err)
	}
	if err := backend.RemoveOwnedLink(t.Context(), owner, tunnel); err != nil || len(f.writes) != 5 {
		t.Fatalf("repeat cleanup mutated state: %v", err)
	}
}

func TestGRELinkRefusesForeignAndUnknown(t *testing.T) {
	cases := []struct {
		name string
		edit func(*LinuxGRELink, *greMutationFixture)
	}{
		{"no-authority", func(_ *LinuxGRELink, f *greMutationFixture) { f.block = true }},
		{"unreadable", func(_ *LinuxGRELink, f *greMutationFixture) { f.readsFail = errFixtureFailure }},
		{"foreign-alias", func(_ *LinuxGRELink, f *greMutationFixture) {
			f.current = &f.first
			f.current.attrs[syscall.IFLA_IFALIAS] = nlText("foreign")
		}},
		{"dummy-with-owner-alias", func(_ *LinuxGRELink, f *greMutationFixture) {
			f.current = &f.first
			f.current.attrs[syscall.IFLA_LINKINFO] = linkInfo("dummy", nil)
		}},
		{"foreign-v4", func(_ *LinuxGRELink, f *greMutationFixture) {
			f.current = &f.first
			f.ipv4 = []greAddress{{local: f.drawing.RemoteInner}}
		}},
		{"foreign-v6", func(_ *LinuxGRELink, f *greMutationFixture) {
			f.current = &f.first
			f.ipv6 = true
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			backend, f, owner, tunnel := newGRELinkFixture(t)
			tc.edit(backend, f)
			if _, err := backend.PrepareOwnedLink(t.Context(), owner, tunnel); err == nil {
				t.Fatal("prepare accepted unconfirmed state")
			}
			if err := backend.RemoveOwnedLink(t.Context(), owner, tunnel); err == nil || len(f.writes) != 0 {
				t.Fatalf("cleanup accepted unconfirmed state or attempted writes: %v, %v", err, f.writes)
			}
		})
	}
	t.Run("no-gre-driver", func(t *testing.T) {
		backend, f, owner, tunnel := newGRELinkFixture(t)
		backend.available = func() bool { return false }
		if _, err := backend.PrepareOwnedLink(t.Context(), owner, tunnel); !errors.Is(err, ErrNativeGREUnready) || len(f.writes) != 0 {
			t.Fatalf("an unavailable driver was used: %v", err)
		}
	})
	t.Run("wrong-namespace-and-stale-generation", func(t *testing.T) {
		backend, f, owner, tunnel := newGRELinkFixture(t)
		other := owner
		other.Namespace++
		if _, err := backend.PrepareOwnedLink(t.Context(), other, tunnel); !errors.Is(err, ErrNativeGREInvalid) {
			t.Fatalf("wrong namespace accepted: %v", err)
		}
		other = owner
		other.Generation = testID(91)
		if _, err := backend.PrepareOwnedLink(t.Context(), other, tunnel); !errors.Is(err, ErrNativeGREConflict) || f.openCount != 0 {
			t.Fatalf("stale generation opened a socket: %v", err)
		}
	})
}

func TestGRELinkRecoversFromLostACK(t *testing.T) {
	for _, step := range []string{"create", "addrgen-off", "address", "up"} {
		t.Run(step, func(t *testing.T) {
			backend, f, owner, tunnel := newGRELinkFixture(t)
			f.fail[step] = errFixtureFailure
			if _, err := backend.PrepareOwnedLink(t.Context(), owner, tunnel); !errors.Is(err, errFixtureFailure) {
				t.Fatalf("ambiguous mutation returned success: %v", err)
			}
			delete(f.fail, step)
			if _, err := backend.PrepareOwnedLink(t.Context(), owner, tunnel); err != nil ||
				!slices.Equal(f.writes, []string{"create", "addrgen-off", "address", "up"}) {
				t.Fatalf("retry lost or replayed a completed mutation: %v, %v", err, f.writes)
			}
			f.fail["remove"] = errFixtureFailure
			if err := backend.RemoveOwnedLink(t.Context(), owner, tunnel); err != nil || f.current != nil {
				t.Fatalf("read-confirmed cleanup failed after lost ACK: %v", err)
			}
		})
	}
	t.Run("exclusive-create-collision", func(t *testing.T) {
		backend, f, owner, tunnel := newGRELinkFixture(t)
		f.fail["create"] = syscall.EEXIST
		if _, err := backend.PrepareOwnedLink(t.Context(), owner, tunnel); !errors.Is(err, syscall.EEXIST) ||
			!slices.Equal(f.writes, []string{"create"}) {
			t.Fatalf("collision led to other writes: %v, %v", err, f.writes)
		}
	})
	t.Run("cleanup-requires-confirmed-absence", func(t *testing.T) {
		backend, f, owner, tunnel := newGRELinkFixture(t)
		if _, err := backend.PrepareOwnedLink(t.Context(), owner, tunnel); err != nil {
			t.Fatal(err)
		}
		f.fail["remove"] = syscall.EPERM
		if err := backend.RemoveOwnedLink(t.Context(), owner, tunnel); !errors.Is(err, ErrNativeGREConflict) || f.current == nil {
			t.Fatalf("unconfirmed deletion was acknowledged: %v", err)
		}
	})
}

func TestGRELinkEncodesOnlyTheOwnedProjection(t *testing.T) {
	_, id, owner, tunnel := ownerFixture(t)
	alias, err := GRETunnelAlias(id, owner, tunnel)
	if err != nil {
		t.Fatal(err)
	}
	raw := greCreateData(tunnel, alias)
	if binary.NativeEndian.Uint32(raw[4:]) != 0 || binary.NativeEndian.Uint32(raw[8:]) != 0 {
		t.Fatal("creation targets an existing device or brings it up")
	}
	attrs, err := parseGREAttrs(raw[syscall.SizeofIfInfomsg:], true)
	if err != nil || !netlinkString(attrs[syscall.IFLA_IFALIAS], alias) || len(attrs) != 4 {
		t.Fatalf("creation omitted the exact ownership marker or added another action: %v", err)
	}
	drawing := greLinkSnapshot{hardware: syscall.ARPHRD_IPGRE, index: 66, flags: syscall.IFF_POINTOPOINT, attrs: attrs}
	if err := checkGRELinkMaterial(drawing, tunnel, alias); err != nil {
		t.Fatalf("encoded GRE material did not roundtrip: %v", err)
	}
	address := greInnerData(66, tunnel)
	parsed, err := parseGREAddress(address)
	if err != nil || parsed.local != tunnel.LocalInner.Addr() || parsed.peer != parsed.local ||
		parsed.prefix != 31 || parsed.flags != ifaPermanent|ifaNoPrefixRoute ||
		binary.NativeEndian.Uint32(address[4:]) != 66 {
		t.Fatalf("wrong /31 address request: %+v, %v", parsed, err)
	}
	marker := greOwnerAliasData(66, alias)
	fields, err := parseGREAttrs(marker[syscall.SizeofIfInfomsg:], true)
	if err != nil || len(fields) != 1 || !netlinkString(fields[syscall.IFLA_IFALIAS], alias) ||
		binary.NativeEndian.Uint32(marker[4:]) != 66 || binary.NativeEndian.Uint32(marker[8:]) != 0 ||
		binary.NativeEndian.Uint32(marker[12:]) != 0 {
		t.Fatalf("owner marker request would change more than alias on the expected ifindex: %v", err)
	}
}

func TestGRELinkMutationACK(t *testing.T) {
	const seq, port = 8, 17
	request := netlinkGREFixture(syscall.RTM_NEWLINK, syscall.NLM_F_REQUEST|syscall.NLM_F_ACK, seq, port, nil)
	receipt := func(errno uint32, baked []byte, actualSequence uint32) []byte {
		return netlinkGREFixture(syscall.NLMSG_ERROR, 0, actualSequence, port, append(nlU32(errno), baked...))
	}
	if err := parseGREWriteACK(receipt(0, request, seq), request); err != nil {
		t.Fatalf("kernel ACK was not accepted: %v", err)
	}
	if err := parseGREWriteACK(receipt(^uint32(syscall.EEXIST-1), request, seq), request); !errors.Is(err, ErrNativeGREConflict) {
		t.Fatalf("kernel EEXIST lost: %v", err)
	}
	wrong := slices.Clone(request)
	binary.NativeEndian.PutUint16(wrong[4:], syscall.RTM_DELLINK)
	for _, response := range [][]byte{receipt(0, wrong, seq), receipt(0, request, seq+1), receipt(0, nil, seq)} {
		if err := parseGREWriteACK(response, request); !errors.Is(err, ErrNativeGREConflict) {
			t.Fatalf("unmatched ACK accepted: %v", err)
		}
	}
}

func TestGRELinkCleanupRecoversPriorGeneration(t *testing.T) {
	backend, f, owner, tunnel := newGRELinkFixture(t)
	f.fail["create"] = errFixtureFailure
	if _, err := backend.PrepareOwnedLink(t.Context(), owner, tunnel); !errors.Is(err, errFixtureFailure) {
		t.Fatalf("lost creation ACK was not retained: %v", err)
	}
	local := backend.local
	local.Generation = testID(95)
	restored, err := NewLinuxGRELink(local, backend.id, func(_ context.Context, end Endpoint, id JournalIdentity, checked Owner, spec Tunnel, action GRELinkAction) (func(), error) {
		if end != local || id != backend.id || checked != owner || spec != tunnel || action != GRERemoveLink {
			return nil, ErrNativeGREConflict
		}
		f.held = true
		return func() { f.held = false }, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	restored.open = backend.open
	if err := restored.RemoveOwnedLink(t.Context(), owner, tunnel); err != nil || f.current != nil ||
		!slices.Equal(f.writes, []string{"create", "remove"}) {
		t.Fatalf("restart cleanup did not remove the exact staged link: %v, %v", err, f.writes)
	}
}
