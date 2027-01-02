package exitrights

import (
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
)

func personalSourceSnapshot(node uuid.UUID, addressID, localIP, publicIP string, observed time.Time) AddressSnapshot {
	return AddressSnapshot{
		Schema: 1, NodeID: node.String(), Generation: uuid.New().String(), Revision: "1", ObservedAt: observed.UTC().Format(time.RFC3339),
		Addresses: []AddressObservation{{
			ID: addressID, Interface: "eth0", LocalIP: localIP, PrefixLength: 24, Up: true, Kind: AddressKindHost,
			Observations: []AddressProbe{{Observer: "first", PublicIP: publicIP, Status: ProbeOK}, {Observer: "second", PublicIP: publicIP, Status: ProbeOK}},
		}},
		Routes: []AddressRoute{},
	}
}

func TestResolvePersonalSnapshotRequiresFreshUniqueIPv4Evidence(t *testing.T) {
	now := time.Date(2026, 12, 27, 18, 0, 0, 0, time.UTC)
	node := uuid.New()
	addressID := StableAddressID(node, "eth0", "10.77.0.11").String()
	valid := personalSourceSnapshot(node, addressID, "10.77.0.11", "1.2.3.4", now.Add(-time.Minute))
	expires := now.Add(time.Minute)
	got, err := resolvePersonalSnapshot(valid, addressID, "1.2.3.4", node, now, expires)
	if err != nil || got.AddressID != addressID || got.LocalIP != "10.77.0.11" || got.PublicIP != "1.2.3.4" || !got.ExpiresAt.Equal(expires) {
		t.Fatalf("valid source=%+v err=%v", got, err)
	}

	cases := []struct {
		name string
		make func(AddressSnapshot) AddressSnapshot
		want error
	}{
		{name: "stale", make: func(s AddressSnapshot) AddressSnapshot {
			s.ObservedAt = now.Add(-3 * time.Minute).Format(time.RFC3339)
			return s
		}, want: ErrUnconfirmed},
		{name: "missing id", make: func(s AddressSnapshot) AddressSnapshot { s.Addresses[0].ID = uuid.New().String(); return s }, want: ErrInvalidSnapshot},
		{name: "changed public ip", make: func(s AddressSnapshot) AddressSnapshot {
			s.Addresses[0].Observations[0].PublicIP = "1.2.3.5"
			s.Addresses[0].Observations[1].PublicIP = "1.2.3.5"
			return s
		}, want: ErrIPMismatch},
		{name: "one observer", make: func(s AddressSnapshot) AddressSnapshot {
			s.Addresses[0].Observations = s.Addresses[0].Observations[:1]
			return s
		}, want: ErrUnconfirmed},
		{name: "duplicate local", make: func(s AddressSnapshot) AddressSnapshot {
			extra := s.Addresses[0]
			extra.Interface = "eth1"
			extra.ID = StableAddressID(node, "eth1", extra.LocalIP).String()
			extra.Observations = append([]AddressProbe(nil), extra.Observations...)
			extra.Observations[0].PublicIP = "1.2.3.5"
			extra.Observations[1].PublicIP = "1.2.3.5"
			s.Addresses = append(s.Addresses, extra)
			return s
		}, want: ErrConflict},
		{name: "duplicate public", make: func(s AddressSnapshot) AddressSnapshot {
			extra := s.Addresses[0]
			extra.ID = StableAddressID(node, "eth1", "10.77.0.12").String()
			extra.Interface = "eth1"
			extra.LocalIP = "10.77.0.12"
			s.Addresses = append(s.Addresses, extra)
			return s
		}, want: ErrUnconfirmed},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			base := personalSourceSnapshot(node, addressID, "10.77.0.11", "1.2.3.4", now.Add(-time.Minute))
			_, err := resolvePersonalSnapshot(tc.make(base), addressID, "1.2.3.4", node, now, expires)
			if !errors.Is(err, tc.want) {
				t.Fatalf("err=%v, want %v", err, tc.want)
			}
		})
	}
	ipv6IP := "2001:db8::11"
	ipv6ID := StableAddressID(node, "eth0", ipv6IP).String()
	ipv6 := personalSourceSnapshot(node, ipv6ID, ipv6IP, "1.2.3.4", now.Add(-time.Minute))
	if _, err := resolvePersonalSnapshot(ipv6, ipv6ID, "1.2.3.4", node, now, expires); !errors.Is(err, ErrIPMismatch) {
		t.Fatalf("IPv6 source err=%v, want %v", err, ErrIPMismatch)
	}
}
