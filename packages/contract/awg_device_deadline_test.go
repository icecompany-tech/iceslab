package contract

import (
	"testing"
	"time"
)

func TestAWGDeviceLeaseUsesEarlierAccountDeadline(t *testing.T) {
	now := time.Unix(1_900_000_000, 500_000_000)
	roster := validAWGDeviceSnapshot()
	short, long := now.Add(23*time.Second), now.Add(time.Hour)
	for _, c := range []struct {
		end  *time.Time
		want int64
	}{{nil, now.Unix() + 120}, {&long, now.Unix() + 120}, {&short, short.Unix()}} {
		lease, err := NewAWGDeviceLease(roster, 0, c.end, now)
		if err != nil || lease.ExpiresAt != c.want || lease.PreviousExpiresAt != 0 || lease.Snapshot.Version != roster.Version {
			t.Fatal("incorrect initial cutoff")
		}
	}
	previous := now.Unix() + 15
	renewed, err := NewAWGDeviceLease(roster, previous, &short, now)
	if err != nil || renewed.PreviousExpiresAt != previous || renewed.ExpiresAt != short.Unix() {
		t.Fatal("wrong renewal cutoff")
	}
	for _, end := range []time.Time{now, now.Add(100 * time.Millisecond), now.Add(-time.Hour), time.Unix(previous, 0)} {
		if _, err := NewAWGDeviceLease(roster, previous, &end, now); err == nil {
			t.Fatal("renewed without remaining authorization")
		}
	}
	// Revocation must remain deliverable once the subscription has expired.
	roster.Devices = []AWGDevice{}
	roster.BindingDigest = ""
	revoked, err := NewAWGDeviceLease(roster, 0, &now, now)
	if err != nil || revoked.ExpiresAt != 0 {
		t.Fatal("expired account could not withdraw")
	}
}
