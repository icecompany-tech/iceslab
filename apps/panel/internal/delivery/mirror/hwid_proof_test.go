package mirror

import (
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/snapshot"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/contract"
)

func TestMirrorHWIDFreshSourceProof(t *testing.T) {
	userID := uuid.MustParse("10000000-0000-4000-8000-000000000001")
	const token = "fixture-token-hash"
	known := contract.HWIDDeviceHash(userID, "phone")
	late := contract.HWIDDeviceHash(userID, "removed-laptop")
	start := time.Date(2026, 12, 4, 0, 0, 0, 0, time.UTC)

	for _, finalStatus := range []int{http.StatusOK, http.StatusNotModified} {
		t.Run(http.StatusText(finalStatus), func(t *testing.T) {
			clock := &retentionClock{now: start}
			m := New(clock)
			rows := snapshot.Snapshot{Users: []contract.UserRecord{{
				ID: userID.String(), TokenSHA256: token, Status: "active",
				HWID: &contract.HWIDSnapshot{Limit: new(int32(1)), DeviceHashes: []string{known}},
			}}}
			publisher := snapshot.NewPublisher(func(context.Context) (snapshot.Snapshot, error) {
				return rows, nil
			}, clock)
			handler := snapshot.Handler(publisher, 0)
			var finish func(bool)
			var status int
			advanceAfterResponse := false
			client := &http.Client{Transport: proofTransport(func(r *http.Request) (*http.Response, error) {
				w := httptest.NewRecorder()
				handler.ServeHTTP(w, r)
				status = w.Code
				if advanceAfterResponse {
					// The DB confirmation preceded the lookup response, even
					// though the snapshot arrives at the mirror after it.
					clock.now = clock.now.Add(time.Second)
					finish(true)
					clock.now = clock.now.Add(time.Second)
					advanceAfterResponse = false
				}
				return w.Result(), nil
			})}
			puller := NewPuller(client, "https://snapshot.test", m, slog.Default())
			pull := func(want int) {
				t.Helper()
				if err := puller.Once(t.Context()); err != nil || status != want {
					t.Fatalf("snapshot status %d, want %d: %v", status, want, err)
				}
			}
			recheck := func(want bool) {
				t.Helper()
				if got := m.RecheckKnownHWID(token, userID.String(), known); got != want {
					t.Fatalf("known HWID recheck = %t, want %t", got, want)
				}
			}

			pull(http.StatusOK)
			finish = m.TrackNewHWID(token, userID.String(), late)
			if finish == nil {
				t.Fatal("new HWID lookup was not tracked")
			}
			recheck(true)
			advanceAfterResponse = true
			pull(http.StatusNotModified)
			recheck(true)

			// A poll at the exact completion timestamp is insufficient.
			clock.now = clock.now.Add(-time.Second)
			pull(http.StatusNotModified)
			recheck(true)
			clock.now = clock.now.Add(2 * time.Second)

			// Apply is local even when given the exact ETag from the publisher.
			if err := m.Apply(m.Fingerprint(), rows, nil); err != nil {
				t.Fatal(err)
			}
			recheck(true)
			pull(http.StatusNotModified)
			recheck(true)

			// Reinstall through the puller using an older proof.
			clock.now = clock.now.Add(-3 * time.Second)
			rows.Users[0].Username = "updated"
			pull(http.StatusOK)
			recheck(true)

			clock.now = clock.now.Add(4 * time.Second)
			if finalStatus == http.StatusOK {
				rows.Users[0].Username = "updated again"
			}
			pull(finalStatus)
			recheck(false)
		})
	}
}

func TestMirrorKnownHWIDTouchWaitsForFreshSourceProof(t *testing.T) {
	userID := uuid.MustParse("10000000-0000-4000-8000-000000000001")
	const token = "fixture-known-touch-token"
	known := contract.HWIDDeviceHash(userID, "phone")
	laptop := contract.HWIDDeviceHash(userID, "laptop")
	start := time.Date(2026, 12, 4, 0, 0, 0, 0, time.UTC)

	for _, finalStatus := range []int{http.StatusOK, http.StatusNotModified} {
		t.Run(http.StatusText(finalStatus), func(t *testing.T) {
			clock := &retentionClock{now: start}
			m := New(clock)
			rows := snapshot.Snapshot{Users: []contract.UserRecord{{
				ID: userID.String(), TokenSHA256: token, Status: "active",
				HWID: &contract.HWIDSnapshot{Limit: new(int32(1)), DeviceHashes: []string{known}},
			}}}
			publisher := snapshot.NewPublisher(func(context.Context) (snapshot.Snapshot, error) {
				return rows, nil
			}, clock)
			handler := snapshot.Handler(publisher, 0)
			var status int
			var finish func(bool, bool)
			beforeProof := false
			client := &http.Client{Transport: proofTransport(func(r *http.Request) (*http.Response, error) {
				w := httptest.NewRecorder()
				handler.ServeHTTP(w, r)
				status = w.Code
				if beforeProof {
					if !m.RecheckKnownHWID(token, userID.String(), known) {
						t.Fatal("known HWID stopped requiring proof before delivery")
					}
					clock.now = clock.now.Add(time.Second)
					finish(true, true)
					if !m.RecheckKnownHWID(token, userID.String(), known) {
						t.Fatal("known HWID touch did not remain pending before proof")
					}
					beforeProof = false
				}
				return w.Result(), nil
			})}
			puller := NewPuller(client, "https://snapshot.test", m, slog.Default())
			pull := func(want int) {
				t.Helper()
				if err := puller.Once(t.Context()); err != nil || status != want {
					t.Fatalf("snapshot status %d, want %d: %v", status, want, err)
				}
			}

			pull(http.StatusOK)
			finishLaptop := m.TrackNewHWID(token, userID.String(), laptop)
			if finishLaptop == nil {
				t.Fatal("initial laptop registration was not tracked")
			}
			finishLaptop(true)
			clock.now = clock.now.Add(time.Second)
			finish = m.TrackKnownHWID(token, userID.String(), known)
			if finish == nil {
				t.Fatal("known HWID lookup was not tracked")
			}
			if !m.RecheckKnownHWID(token, userID.String(), known) {
				t.Fatal("known HWID was allowed before a fresh proof")
			}
			if finalStatus == http.StatusOK {
				rows.Users[0].Username = "changed"
			}
			beforeProof = true
			pull(finalStatus)
			if m.RecheckKnownHWID(token, userID.String(), known) {
				t.Fatal("fresh proof did not clear the touched known HWID")
			}
		})
	}
}

func TestMirrorKnownHWIDTouchPreservesCurrentRosterRecheck(t *testing.T) {
	userID := uuid.MustParse("10000000-0000-4000-8000-000000000001")
	const token = "fixture-known-touch-current-roster"
	phone := contract.HWIDDeviceHash(userID, "phone")
	laptop := contract.HWIDDeviceHash(userID, "laptop")
	clock := &retentionClock{now: time.Date(2026, 12, 4, 0, 0, 0, 0, time.UTC)}
	m := New(clock)
	install := func(fingerprint, device string) {
		t.Helper()
		rows := snapshot.Snapshot{Users: []contract.UserRecord{{
			ID: userID.String(), TokenSHA256: token, Status: "active",
			HWID: &contract.HWIDSnapshot{Limit: new(int32(1)), DeviceHashes: []string{device}},
		}}}
		if err := m.Apply(fingerprint, rows, nil); err != nil {
			t.Fatal(err)
		}
	}

	install("phone", phone)
	finishPhone := m.TrackKnownHWID(token, userID.String(), phone)
	if finishPhone == nil {
		t.Fatal("known phone lookup was not tracked")
	}
	install("laptop", laptop)
	finishPhone(true, true)
	if !m.RecheckKnownHWID(token, userID.String(), laptop) {
		t.Fatal("known laptop lost recheck after a delayed phone touch")
	}
}

func TestMirrorHWIDReregisteredKnownDevice(t *testing.T) {
	userID := uuid.MustParse("10000000-0000-4000-8000-000000000001")
	const token = "fixture-token-hash"
	phone := contract.HWIDDeviceHash(userID, "phone")
	laptop := contract.HWIDDeviceHash(userID, "laptop")
	clock := &retentionClock{now: time.Date(2026, 12, 4, 0, 0, 0, 0, time.UTC)}
	m := New(clock)
	install := func(fingerprint, device string) {
		t.Helper()
		rows := snapshot.Snapshot{Users: []contract.UserRecord{{
			ID: userID.String(), TokenSHA256: token, Status: "active",
			HWID: &contract.HWIDSnapshot{Limit: new(int32(1)), DeviceHashes: []string{device}},
		}}}
		if err := m.Apply(fingerprint, rows, nil); err != nil {
			t.Fatal(err)
		}
	}

	install("phone", phone)
	finishLaptop := m.TrackNewHWID(token, userID.String(), laptop)
	if finishLaptop == nil {
		t.Fatal("laptop check was not tracked")
	}
	finishLaptop(true)
	finishPhone := m.TrackKnownHWID(token, userID.String(), phone)
	if finishPhone == nil {
		t.Fatal("phone recheck was not tracked")
	}

	// The old laptop snapshot arrives while the response that re-registers
	// the phone is still in flight.
	install("delayed-laptop", laptop)
	if !m.RecheckKnownHWID(token, userID.String(), laptop) {
		t.Fatal("an in-flight recheck allowed a device from the delayed snapshot")
	}
	finishPhone(true, false)
	if !m.RecheckKnownHWID(token, userID.String(), laptop) {
		t.Fatal("re-registering the phone cleared the check for the delayed laptop")
	}

	// A delayed touch for the known phone must retain the recheck while the
	// replacement roster still omits that phone.
	finishTouchedPhone := m.TrackKnownHWID(token, userID.String(), phone)
	if finishTouchedPhone == nil {
		t.Fatal("known phone touch was not tracked")
	}
	finishTouchedPhone(true, true)
	if !m.RecheckKnownHWID(token, userID.String(), phone) {
		t.Fatal("delayed known-phone touch cleared its replacement recheck")
	}

	// A roster containing the phone can also predate its re-registration.
	clock.now = clock.now.Add(time.Second)
	install("delayed-phone", phone)
	if !m.RecheckKnownHWID(token, userID.String(), phone) {
		t.Fatal("a matching local roster cleared the re-registration check")
	}
}
