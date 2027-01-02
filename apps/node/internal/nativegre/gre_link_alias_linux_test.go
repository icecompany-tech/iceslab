package nativegre

import (
	"errors"
	"slices"
	"strings"
	"syscall"
	"testing"
)

func TestGRELinkMarksOnlyItsFreshExclusiveCreate(t *testing.T) {
	for _, explicitEmpty := range []bool{false, true} {
		backend, f, owner, tunnel := newGRELinkFixture(t)
		f.omitCreateAlias = true
		if explicitEmpty {
			f.afterCreate = func(f *greMutationFixture) { f.current.attrs[syscall.IFLA_IFALIAS] = nlText("") }
		}
		idx, err := backend.PrepareOwnedLink(t.Context(), owner, tunnel)
		want := []string{"create", "mark-owner", "addrgen-off", "address", "up"}
		if err != nil || idx != f.first.index || !slices.Equal(f.writes, want) {
			t.Fatalf("prepare after kernel omission = %d, %v, writes %v", idx, err, f.writes)
		}
		if _, err := backend.PrepareOwnedLink(t.Context(), owner, tunnel); err != nil || !slices.Equal(f.writes, want) {
			t.Fatalf("retry attempted ownership marking again: %v, %v", err, f.writes)
		}
		if err := backend.RemoveOwnedLink(t.Context(), owner, tunnel); err != nil || f.current != nil {
			t.Fatalf("owned cleanup failed: %v", err)
		}
	}
}

func TestGRELinkNeverAdoptsAnExistingUnmarkedDevice(t *testing.T) {
	for _, step := range []string{"create", "mark-owner"} {
		t.Run(step, func(t *testing.T) {
			backend, f, owner, tunnel := newGRELinkFixture(t)
			f.omitCreateAlias, f.dropAliasWrite = true, true
			f.fail[step] = errFixtureFailure
			if _, err := backend.PrepareOwnedLink(t.Context(), owner, tunnel); !errors.Is(err, errFixtureFailure) {
				t.Fatalf("unconfirmed %s accepted: %v", step, err)
			}
			writes := slices.Clone(f.writes)
			delete(f.fail, step)
			if _, err := backend.PrepareOwnedLink(t.Context(), owner, tunnel); !errors.Is(err, ErrNativeGREConflict) ||
				!strings.Contains(err.Error(), "GRE link owner marker missing") {
				t.Fatalf("subsequent attempt adopted an unmarked device: %v", err)
			}
			if err := backend.RemoveOwnedLink(t.Context(), owner, tunnel); !errors.Is(err, ErrNativeGREConflict) ||
				f.current == nil || !emptyGREOwnerMarker(*f.current) || !slices.Equal(f.writes, writes) {
				t.Fatalf("unmarked device changed: %v, %v", err, f.writes)
			}
		})
	}
	t.Run("acked-marker-without-readback", func(t *testing.T) {
		backend, f, owner, tunnel := newGRELinkFixture(t)
		f.omitCreateAlias, f.dropAliasWrite = true, true
		if _, err := backend.PrepareOwnedLink(t.Context(), owner, tunnel); !errors.Is(err, ErrNativeGREConflict) ||
			!slices.Equal(f.writes, []string{"create", "mark-owner"}) {
			t.Fatalf("prepare continued without read-back confirming ownership: %v, %v", err, f.writes)
		}
	})
	t.Run("lost-marker-ack-with-exact-marker", func(t *testing.T) {
		backend, f, owner, tunnel := newGRELinkFixture(t)
		f.omitCreateAlias = true
		f.fail["mark-owner"] = errFixtureFailure
		if _, err := backend.PrepareOwnedLink(t.Context(), owner, tunnel); !errors.Is(err, errFixtureFailure) {
			t.Fatalf("lost marker ACK was acknowledged: %v", err)
		}
		delete(f.fail, "mark-owner")
		if _, err := backend.PrepareOwnedLink(t.Context(), owner, tunnel); err != nil ||
			!slices.Equal(f.writes, []string{"create", "mark-owner", "addrgen-off", "address", "up"}) {
			t.Fatalf("retry did not verify the exact existing marker: %v, %v", err, f.writes)
		}
	})
}

func TestGRELinkRechecksBeforeMarkerWrite(t *testing.T) {
	cases := []struct {
		name string
		edit func(*greMutationFixture)
	}{
		{"foreign-v4", func(f *greMutationFixture) {
			f.ipv4 = slices.Clone(f.inner)
		}},
		{"foreign-v6", func(f *greMutationFixture) { f.ipv6 = true }},
		{"wrong-name", func(f *greMutationFixture) { f.current.attrs[syscall.IFLA_IFNAME] = nlText("unexpected") }},
		{"wrong-type", func(f *greMutationFixture) { f.current.hardware = syscall.ARPHRD_ETHER }},
		{"malformed-marker", func(f *greMutationFixture) { f.current.attrs[syscall.IFLA_IFALIAS] = nil }},
		{"foreign-marker", func(f *greMutationFixture) { f.current.attrs[syscall.IFLA_IFALIAS] = nlText("foreign") }},
		{"changed-index", func(f *greMutationFixture) {
			f.atIndexRead = func(f *greMutationFixture) { f.current.index++ }
		}},
		{"changed-mtu", func(f *greMutationFixture) {
			f.atIndexRead = func(f *greMutationFixture) { f.current.attrs[syscall.IFLA_MTU] = nlU32(1321) }
		}},
		{"changed-state", func(f *greMutationFixture) {
			f.atIndexRead = func(f *greMutationFixture) { f.current.flags |= syscall.IFF_UP }
		}},
		{"marker-appeared", func(f *greMutationFixture) {
			f.atIndexRead = func(f *greMutationFixture) { f.current.attrs[syscall.IFLA_IFALIAS] = nlText("foreign") }
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			backend, f, owner, tunnel := newGRELinkFixture(t)
			f.omitCreateAlias = true
			f.afterCreate = tc.edit
			if _, err := backend.PrepareOwnedLink(t.Context(), owner, tunnel); !errors.Is(err, ErrNativeGREConflict) ||
				!slices.Equal(f.writes, []string{"create"}) {
				t.Fatalf("unconfirmed state reached a marker write: %v, %v", err, f.writes)
			}
		})
	}
}
