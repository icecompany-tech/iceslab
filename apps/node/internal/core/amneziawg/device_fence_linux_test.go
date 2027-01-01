//go:build linux

package amneziawg

import (
	"bytes"
	"net/netip"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestDeviceFenceBatch(t *testing.T) {
	now := time.Date(2026, time.December, 30, 12, 34, 56, 987654321, time.FixedZone("fixture", 3*60*60))
	base := now.UTC().Truncate(time.Second)
	leases := []deviceFenceLease{
		{IP: netip.MustParseAddr("10.66.66.2"), Until: base.Add(30 * time.Second)},
		{IP: netip.MustParseAddr("10.77.77.2"), Until: base.Add(60 * time.Second)},
	}
	original := slices.Clone(leases)
	batch, err := deviceFenceBatch("awg0", 7, now, leases)
	if err != nil {
		t.Fatal(err)
	}
	if len(batch) == 0 {
		t.Fatal("empty device fence batch")
	}
	for _, want := range []string{
		"create table inet",
		"prerouting",
		"postrouting",
		`iifname "awg0"`,
		`oifname "awg0"`,
		"10.66.66.2",
		"10.77.77.2",
		"ip saddr",
		"ip daddr",
		"flags timeout",
		`meta time < "2026-12-30 09:35:26"`,
		"drop",
	} {
		if !strings.Contains(string(batch), want) {
			t.Errorf("device fence batch lacks %q", want)
		}
	}
	if !strings.Contains(string(batch), "meta iif 7") || !strings.Contains(string(batch), "meta oif 7") {
		t.Error("device fence batch lacks the interface index")
	}
	if strings.Count(string(batch), "timeout") < 2 || strings.Count(string(batch), "drop") < 2 {
		t.Error("device fence batch does not contain independent timed drops")
	}
	if !slices.Equal(leases, original) {
		t.Fatal("device fence builder mutated its input")
	}
	closed, err := deviceFenceBatch("awg0", 7, now, []deviceFenceLease{})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(closed), "add element") || !strings.Contains(string(closed), "counter drop") {
		t.Fatal("empty roster did not render a closed interface")
	}
	v3Batch, err := deviceFenceBatch(V3Interface, 9, now, leases)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(v3Batch), `meta iifname "`+V3Interface+`"`) || !strings.Contains(string(v3Batch), "meta iif 9") {
		t.Fatal("AWG3 device fence did not use its interface and index")
	}

	reordered := []deviceFenceLease{leases[1], leases[0]}
	reorderedBatch, err := deviceFenceBatch("awg0", 7, now, reordered)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(batch, reorderedBatch) {
		t.Fatal("device fence batch depends on lease order")
	}

	tooMany := make([]deviceFenceLease, 257)
	for i := range tooMany {
		tooMany[i] = deviceFenceLease{
			IP:    netip.AddrFrom4([4]byte{10, 0, byte(i / 254), byte(i%254 + 1)}),
			Until: base.Add(time.Second),
		}
	}
	if _, err := deviceFenceBatch("awg0", 7, now, tooMany); err == nil {
		t.Error("accepted more than 256 device leases")
	}
}

func TestDeviceFenceBatchRejectsInvalidInput(t *testing.T) {
	now := time.Date(2026, time.December, 30, 12, 34, 56, 987654321, time.UTC)
	base := now.Truncate(time.Second)
	valid := deviceFenceLease{IP: netip.MustParseAddr("10.66.66.2"), Until: base.Add(time.Second)}
	maxInt32 := int(^uint32(0) >> 1)

	cases := []struct {
		name   string
		iface  string
		index  int
		leases []deviceFenceLease
	}{
		{name: "nil leases", iface: "awg0", index: 7, leases: nil},
		{name: "wrong interface", iface: "awg1", index: 7, leases: []deviceFenceLease{valid}},
		{name: "zero index", iface: "awg0", index: 0, leases: []deviceFenceLease{valid}},
		{name: "index too large", iface: "awg0", index: maxInt32 + 1, leases: []deviceFenceLease{valid}},
		{name: "loopback", iface: "awg0", index: 7, leases: []deviceFenceLease{{IP: netip.MustParseAddr("127.0.0.1"), Until: valid.Until}}},
		{name: "multicast", iface: "awg0", index: 7, leases: []deviceFenceLease{{IP: netip.MustParseAddr("224.0.0.1"), Until: valid.Until}}},
		{name: "ipv6", iface: "awg0", index: 7, leases: []deviceFenceLease{{IP: netip.MustParseAddr("2001:db8::2"), Until: valid.Until}}},
		{name: "duplicate", iface: "awg0", index: 7, leases: []deviceFenceLease{valid, valid}},
		{name: "not after now", iface: "awg0", index: 7, leases: []deviceFenceLease{{IP: valid.IP, Until: base}}},
		{name: "too far ahead", iface: "awg0", index: 7, leases: []deviceFenceLease{{IP: valid.IP, Until: base.Add(121 * time.Second)}}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := deviceFenceBatch(tc.iface, tc.index, now, tc.leases); err == nil {
				t.Fatal("accepted invalid device fence input")
			}
		})
	}
}
