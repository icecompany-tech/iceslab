package mirror

import (
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/snapshot"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/contract"
)

type mirrorHWIDTestClock struct {
	now time.Time
}

func (c *mirrorHWIDTestClock) Now() time.Time { return c.now }

type mirrorHWIDSnapshotUser struct {
	id    uuid.UUID
	token string
	hwids []string
}

func mirrorHWIDSnapshot(users ...mirrorHWIDSnapshotUser) snapshot.Snapshot {
	records := make([]contract.UserRecord, 0, len(users))
	for _, input := range users {
		limit := int32(1)
		hashes := make([]string, 0, len(input.hwids))
		for _, hwid := range input.hwids {
			hashes = append(hashes, contract.HWIDDeviceHash(input.id, hwid))
		}
		slices.Sort(hashes)
		records = append(records, contract.UserRecord{
			ID: input.id.String(), ShortID: input.id.String()[:8], Username: input.id.String()[:8],
			TokenSHA256: input.token, Status: "active", HwidDeviceLimit: &limit,
			HWID: &contract.HWIDSnapshot{Limit: &limit, DeviceHashes: hashes},
		})
	}
	return snapshot.Snapshot{Users: records, DirectHosts: []snapshot.DirectHost{}, DirectSettings: &snapshot.DirectSettings{}}
}

func TestMirrorHWIDReplacementStateMachine(t *testing.T) {
	userA := uuid.MustParse("10000000-0000-4000-8000-000000000001")
	userB := uuid.MustParse("10000000-0000-4000-8000-000000000002")
	const tokenA, tokenB = "token-hash-a", "token-hash-b"
	const phone, laptop, tablet = "phone", "laptop", "tablet"
	knownA := contract.HWIDDeviceHash(userA, phone)
	knownB := contract.HWIDDeviceHash(userB, phone)
	newB := contract.HWIDDeviceHash(userA, laptop)
	newC := contract.HWIDDeviceHash(userA, tablet)
	newD := contract.HWIDDeviceHash(userA, "desktop")
	start := time.Date(2026, 12, 4, 0, 0, 0, 0, time.UTC)
	newMirror := func() (*Mirror, *mirrorHWIDTestClock) {
		clock := &mirrorHWIDTestClock{now: start}
		m := New(clock)
		if err := m.Apply("initial", mirrorHWIDSnapshot(
			mirrorHWIDSnapshotUser{id: userA, token: tokenA, hwids: []string{phone}},
			mirrorHWIDSnapshotUser{id: userB, token: tokenB, hwids: []string{phone}},
		), nil); err != nil {
			t.Fatal("apply initial HWID mirror snapshot")
		}
		return m, clock
	}

	control, _ := newMirror()
	finishControl := control.TrackNewHWID(tokenA, userA.String(), newD)
	if finishControl == nil {
		t.Fatal("start single unconfirmed HWID check")
	}
	if !control.RecheckKnownHWID(tokenA, userA.String(), knownA) {
		t.Fatal("one unconfirmed HWID check did not require the same-user recheck")
	}
	if control.RecheckKnownHWID(tokenB, userB.String(), knownB) {
		t.Fatal("one unconfirmed HWID check affected another user")
	}
	finishControl(false)
	if control.RecheckKnownHWID(tokenA, userA.String(), knownA) {
		t.Fatal("refused HWID check left a recheck mark")
	}

	carry, carryClock := newMirror()
	finishCarry := carry.TrackNewHWID(tokenA, userA.String(), newB)
	if finishCarry == nil {
		t.Fatal("start HWID check for unrelated snapshot carry")
	}
	finishCarry(true)
	carryClock.now = carryClock.now.Add(time.Second)
	if err := carry.Apply("unrelated", mirrorHWIDSnapshot(
		mirrorHWIDSnapshotUser{id: userA, token: tokenA, hwids: []string{phone}},
		mirrorHWIDSnapshotUser{id: userB, token: tokenB, hwids: []string{phone}},
	), nil); err != nil {
		t.Fatal("apply unrelated snapshot with pending HWID")
	}
	if !carry.RecheckKnownHWID(tokenA, userA.String(), knownA) {
		t.Fatal("successful HWID check did not carry across an unrelated snapshot")
	}
	if err := carry.Apply("confirmed", mirrorHWIDSnapshot(
		mirrorHWIDSnapshotUser{id: userA, token: tokenA, hwids: []string{phone, laptop}},
		mirrorHWIDSnapshotUser{id: userB, token: tokenB, hwids: []string{phone}},
	), nil); err != nil {
		t.Fatal("apply confirmed HWID snapshot")
	}
	if carry.RecheckKnownHWID(tokenA, userA.String(), knownA) {
		t.Fatal("confirmed HWID check was not cleaned up")
	}

	identity, _ := newMirror()
	finishLate := identity.TrackNewHWID(tokenA, userA.String(), newB)
	if finishLate == nil {
		t.Fatal("start HWID check before identity drop")
	}
	if err := identity.Apply("other-user", mirrorHWIDSnapshot(mirrorHWIDSnapshotUser{id: userB, token: tokenA, hwids: []string{phone}}), nil); err != nil {
		t.Fatal("apply same-token different-user snapshot")
	}
	if identity.RecheckKnownHWID(tokenA, userB.String(), knownB) {
		t.Fatal("pending HWID check transferred to another user with the same token hash")
	}
	finishLate(true)
	if identity.RecheckKnownHWID(tokenA, userB.String(), knownB) {
		t.Fatal("late HWID response restored a dropped identity")
	}

	overlap, overlapClock := newMirror()
	finishB := overlap.TrackNewHWID(tokenA, userA.String(), newB)
	finishC := overlap.TrackNewHWID(tokenA, userA.String(), newC)
	if finishB == nil || finishC == nil {
		t.Fatal("start overlapping HWID checks")
	}
	if !overlap.RecheckKnownHWID(tokenA, userA.String(), knownA) || overlap.RecheckKnownHWID(tokenB, userB.String(), knownB) {
		t.Fatal("overlapping HWID checks did not scope rechecks to the same user")
	}
	finishB(true)
	if !overlap.RecheckKnownHWID(tokenA, userA.String(), knownA) {
		t.Fatal("successful first overlapping HWID check lost the recheck")
	}
	if err := overlap.Apply("with-b", mirrorHWIDSnapshot(
		mirrorHWIDSnapshotUser{id: userA, token: tokenA, hwids: []string{phone, laptop}},
		mirrorHWIDSnapshotUser{id: userB, token: tokenB, hwids: []string{phone}},
	), nil); err != nil {
		t.Fatal("apply snapshot with first overlapping HWID")
	}
	if !overlap.RecheckKnownHWID(tokenA, userA.String(), knownA) {
		t.Fatal("snapshot with first overlapping HWID removed the active recheck before C completed")
	}
	finishC(true)
	if !overlap.RecheckKnownHWID(tokenA, userA.String(), knownA) {
		t.Fatal("successful second overlapping HWID check lost the recheck before snapshot C")
	}
	overlapClock.now = overlapClock.now.Add(time.Second)
	if err := overlap.Apply("with-b-c", mirrorHWIDSnapshot(
		mirrorHWIDSnapshotUser{id: userA, token: tokenA, hwids: []string{phone, laptop, tablet}},
		mirrorHWIDSnapshotUser{id: userB, token: tokenB, hwids: []string{phone}},
	), nil); err != nil {
		t.Fatal("apply snapshot with both overlapping HWIDs")
	}
	if !overlap.RecheckKnownHWID(tokenA, userA.String(), knownA) {
		t.Fatal("overlapping HWID checks lost the same-user recheck after an overfull local snapshot")
	}
	if overlap.RecheckKnownHWID(tokenB, userB.String(), knownB) {
		t.Fatal("overlapping HWID checks affected the control user after the local snapshot")
	}
}

var _ kernel.Clock = (*mirrorHWIDTestClock)(nil)
