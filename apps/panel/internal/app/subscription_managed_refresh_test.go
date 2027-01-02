package app

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/mirror"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/snapshot"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/contract"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/contract/productaccess"
)

func TestSubscriptionRAWManagedRefresh(t *testing.T) {
	const token, device = "managed-refresh-token", "managed-refresh-phone"
	clock := kernel.FixedClock(time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC))
	now := clock.Now()
	owner, neighbor, newOwner := uuid.New(), uuid.New(), uuid.New()
	credential, newCredential := uuid.New(), uuid.New()
	squad, product, binding, node, profile := uuid.New(), uuid.New(), uuid.New(), uuid.New(), uuid.New()
	tokenHash := ownerChangeTokenHash(token)
	account := func(id, xray uuid.UUID) contract.UserRecord {
		u := ownerChangeUser(id, tokenHash, device, nil)
		u.Credentials.XrayUUID = xray.String()
		u.SquadIDs = []string{squad.String()}
		return u
	}
	fixture := func() snapshot.Snapshot {
		s := ownerChangeSnapshot(account(owner, credential),
			ownerChangeUser(neighbor, ownerChangeTokenHash("managed-refresh-neighbor"), device, nil),
			"managed.example", "Managed",
		)
		h := &s.DirectHosts[0]
		h.ID, h.BindingID, h.NodeID, h.ProfileID = uuid.NewString(), binding.String(), node.String(), profile.String()
		h.Full = &snapshot.FullHostOptions{ClientFormatBlocks: &[]string{}}
		legacy := *h
		legacy.ID, legacy.BindingID, legacy.ProfileID = uuid.NewString(), uuid.NewString(), uuid.NewString()
		legacy.Link.Host, legacy.Link.Port, legacy.Link.Name = "legacy.example", 444, "Legacy"
		s.DirectHosts = append(s.DirectHosts, legacy)
		s.Squads[0].ID = squad.String()
		s.Squads[0].HostGrant = &contract.SquadHostGrant{
			ProfileIDs: []string{profile.String(), legacy.ProfileID},
			HostIDs:    []string{s.DirectHosts[0].ID, legacy.ID},
		}
		s.ProductAccess = &productaccess.Policy{
			Bindings:    []productaccess.Binding{{ProductID: product, BindingID: binding, NodeID: node, ProfileID: profile, Version: 1, Active: true}},
			Assignments: []productaccess.Assignment{{ID: uuid.New(), ProductID: product, UserID: owner, Version: 1, ExpiresAt: now.Add(time.Hour)}},
		}
		return s
	}
	managedRAW := ownerChangeRaw(credential, "managed.example", "Managed")
	legacyRAW := strings.Replace(ownerChangeRaw(credential, "legacy.example", "Legacy"), ":443?", ":444?", 1)

	t.Run("same address different selected host", func(t *testing.T) {
		m := mirror.New(clock)
		s := fixture()
		first, second := &s.DirectHosts[0], &s.DirectHosts[1]
		second.Link = first.Link
		second.Link.Name = "Alternate"
		second.NodeID = uuid.NewString()
		if err := m.Apply("initial", s, nil); err != nil {
			t.Fatal("initial hosts")
		}
		p, err := m.Prepare(token, mirror.ClientRequest{Format: "raw", TopN: 1})
		if err != nil {
			t.Fatal("prepare")
		}
		if body, err := p.Render(now); err != nil || body != managedRAW {
			t.Fatal("unexpected initial selection")
		}
		s.ProductAccess.Assignments[0].Revoked = true
		s.ProductAccess.Assignments[0].Version++
		second.Link.Name = "Updated"
		s.BuiltAt = now
		if err := m.Apply("changed", s, nil); err != nil {
			t.Fatal("revoke first host")
		}
		if _, err := m.RefreshSubscription(p, now); err == nil {
			t.Fatal("refresh promoted a different host")
		}
	})

	for _, format := range []string{"outline", "wgconf", "amneziavpn"} {
		t.Run("single endpoint "+format, func(t *testing.T) {
			m := mirror.New(clock)
			s := fixture()
			if err := m.Apply("before", s, nil); err != nil {
				t.Fatal("initial snapshot")
			}
			p, err := m.Prepare(token, mirror.ClientRequest{Format: format})
			if err != nil {
				t.Fatal("prepare single endpoint")
			}
			s.ProductAccess.Assignments[0].Revoked = true
			s.ProductAccess.Assignments[0].Version++
			s.BuiltAt = now
			if err := m.Apply("after", s, nil); err != nil {
				t.Fatal("revoke")
			}
			if _, err := m.RefreshSubscription(p, now); err == nil {
				t.Fatal("removal could promote an unselected endpoint")
			}
		})
	}

	for _, phase := range []string{"second snapshot", "account deadline", "product deadline", "competing device", "pending device", "late proof", "staging refresh"} {
		t.Run(phase, func(t *testing.T) {
			when := now
			m := mirror.New(pageClockFunc(func() time.Time { return when }))
			apply := func(s snapshot.Snapshot) {
				t.Helper()
				fp, err := snapshot.Fingerprint(s)
				if err != nil || m.Apply(fp, s, nil) != nil {
					t.Fatal("snapshot unavailable")
				}
			}
			s := fixture()
			cutoff := now.Add(time.Second)
			if phase == "account deadline" {
				s.Users[0].ExpireAt = &cutoff
			}
			if phase == "product deadline" {
				s.ProductAccess.Assignments[0].ExpiresAt = cutoff
			}
			apply(s)
			original, err := m.Prepare(token, mirror.ClientRequest{Format: "raw"})
			if err != nil {
				t.Fatal("prepare")
			}
			release := m.WatchSubscriptionDevice(&original, contract.HWIDDeviceHash(owner, device))
			if release == nil {
				t.Fatal("device decision")
			}
			defer release()
			if phase == "staging refresh" {
				original, err = m.RefreshSubscription(original, now)
				if err != nil || !m.CanPublish(original, now) {
					t.Fatal("initial decision failed")
				}
			}
			extension := now.Add(time.Hour)
			if phase == "account deadline" {
				s.Users[0].ExpireAt = &extension
			}
			s.ProductAccess.Assignments[0].ExpiresAt = extension
			s.BuiltAt = now
			s.Users[1].Username = "other-update"
			apply(s)
			if phase == "late proof" {
				if _, err := m.RefreshSubscription(original, now.Add(-time.Millisecond)); err == nil {
					t.Fatal("render predated its proof")
				}
				return
			}
			next, err := m.RefreshSubscription(original, now)
			if err != nil || !m.CanPublish(next, now) {
				t.Fatal("valid refresh refused")
			}
			body, err := next.Render(now)
			if err != nil || !strings.Contains(body, managedRAW) || !strings.Contains(body, legacyRAW) {
				t.Fatal("incomplete refresh")
			}
			switch phase {
			case "second snapshot", "staging refresh":
				s.Users[1].Username = "later-update"
				apply(s)
			case "pending device":
				finish := m.TrackNewHWID(tokenHash, owner.String(), contract.HWIDDeviceHash(owner, "pending-replacement"))
				if finish == nil {
					t.Fatal("missing pending check")
				}
				defer finish(false)
			case "competing device":
				finish := m.TrackNewHWID(tokenHash, owner.String(), contract.HWIDDeviceHash(owner, "later-replacement"))
				if finish == nil {
					t.Fatal("missing second device check")
				}
				finish(true)
			default:
				when = cutoff
			}
			if m.CanPublish(next, now) {
				t.Fatal("stale response was publishable")
			}
			if _, err := m.RefreshSubscription(next, when); err == nil {
				t.Fatal("unexpected second refresh")
			}
		})
	}

	for _, name := range []string{"unchanged grant", "revoked grant", "new grant", "changed credential", "changed HWID", "changed limit", "changed owner", "changed endpoint", "concurrent replacement", "label only"} {
		t.Run(name, func(t *testing.T) {
			m := mirror.New(clock)
			apply := func(s snapshot.Snapshot) {
				t.Helper()
				fp, err := snapshot.Fingerprint(s)
				if err != nil {
					t.Fatal("fingerprint managed subscription snapshot:", err)
				}
				if err := m.Apply(fp, s, nil); err != nil {
					t.Fatal("install managed subscription snapshot:", err)
				}
			}
			s := fixture()
			if name == "new grant" {
				s.ProductAccess.Assignments[0].Denied = true
			}
			apply(s)
			prepared, err := m.Prepare(token, mirror.ClientRequest{Format: "raw"})
			if err != nil {
				t.Fatal("prepare original RAW:", err)
			}
			before, err := prepared.Render(now)
			lines := strings.Split(strings.TrimSpace(before), "\n")
			wantHosts := 2
			if name == "new grant" {
				wantHosts = 1
			}
			if err != nil || len(lines) != wantHosts || slices.Contains(lines, managedRAW) != (wantHosts == 2) || !slices.Contains(lines, legacyRAW) {
				t.Fatalf("fixture must render the expected managed and legacy URIs: %v", err)
			}

			// An in-flight check of another device forces the known HWID down the online path.
			finish := m.TrackNewHWID(tokenHash, owner.String(), contract.HWIDDeviceHash(owner, "other-device"))
			if finish == nil {
				t.Fatal("could not start overlapping device check")
			}
			// End the competing check before the valid response is published.

			log := new(publicRequestLog)
			checks := 0
			h := subscriptionHTTP{
				devices: newDevicePatterns(), held: m, queue: log, clock: clock,
				check: func(_ context.Context, p devicePayload) (contract.HWIDCheck, error) {
					checks++
					finish(false)
					if checks != 1 || p.UserID != owner || p.TokenHash != tokenHash || p.HWID != device {
						t.Fatal("unexpected or repeated online device check")
					}
					s.Users[1].Username = "unrelated-update"
					s.BuiltAt = now
					switch name {
					case "revoked grant":
						s.ProductAccess.Assignments[0].Revoked = true
						s.ProductAccess.Assignments[0].Version++
					case "new grant":
						s.ProductAccess.Assignments[0].Denied = false
						s.ProductAccess.Assignments[0].Version++
					case "changed credential":
						s.Users[0].Credentials.XrayUUID = newCredential.String()
					case "changed HWID":
						s.Users[0].HWID.DeviceHashes = []string{contract.HWIDDeviceHash(owner, "replacement-device")}
					case "changed limit":
						s.Users[0].HWID.Limit = new(int32(2))
						s.Users[0].HwidDeviceLimit = new(int32(2))
					case "label only":
						s.DirectHosts[1].Remark = "Updated"
						s.DirectHosts[1].Link.Name = "Updated"
					case "changed endpoint":
						s.DirectHosts[0].Link.Host = "replacement.example"
					case "concurrent replacement":
						replace := m.TrackNewHWID(tokenHash, owner.String(), contract.HWIDDeviceHash(owner, "laptop"))
						if replace == nil {
							t.Fatal("missing concurrent check")
						}
						replace(true)
					case "changed owner":
						s.Users[0] = account(newOwner, newCredential)
						s.ProductAccess.Assignments[0].UserID = newOwner
					}
					apply(s)
					limit := int32(1)
					return contract.HWIDCheck{Status: "allowed", Active: 1, Limit: &limit, Touched: true}, nil
				},
			}
			req := httptest.NewRequest(http.MethodGet, "/sub/"+token+"/raw", nil)
			req.Header.Set("X-Hwid", device)
			w := httptest.NewRecorder()
			h.ServeHTTP(w, req)

			wantRecords := []string{"raw"}
			switch name {
			case "label only":
				updated := strings.Replace(before, "#Legacy", "#Updated", 1)
				if updated == before || w.Code != http.StatusOK || w.Body.String() != updated {
					t.Fatal("changed label lost or changed the credential")
				}
			case "unchanged grant":
				if w.Code != http.StatusOK || w.Body.String() != before {
					t.Errorf("same grant must preserve full RAW: status=%d, managed=%t, legacy=%t",
						w.Code, strings.Contains(w.Body.String(), managedRAW), strings.Contains(w.Body.String(), legacyRAW))
				}
			case "revoked grant":
				if w.Code != http.StatusOK || strings.TrimSpace(w.Body.String()) != legacyRAW {
					t.Errorf("revoked grant must return only legacy RAW: status=%d", w.Code)
				}
			case "new grant":
				if w.Code == http.StatusServiceUnavailable {
					wantRecords = nil
					if strings.Contains(w.Body.String(), "vless://") {
						t.Error("new grant leaked a URI in the unavailable response")
					}
				} else if w.Code != http.StatusOK || strings.TrimSpace(w.Body.String()) != legacyRAW {
					t.Errorf("new grant must not broaden the in-flight request: status=%d", w.Code)
				}
			case "changed credential", "changed HWID", "changed limit", "changed endpoint", "concurrent replacement":
				wantRecords = nil
				if w.Code != http.StatusServiceUnavailable || strings.Contains(w.Body.String(), "vless://") {
					t.Errorf("incompatible device authorization must fail closed: status=%d", w.Code)
				}
			case "changed owner":
				wantRecords = nil
				if w.Code != http.StatusNotFound || strings.Contains(w.Body.String(), "vless://") {
					t.Errorf("changed owner must return 404 without a subscription: status=%d", w.Code)
				}
			}
			if checks != 1 || !slices.Equal(log.formats, wantRecords) || log.touches != 0 || log.enrollments != 0 {
				t.Errorf("unexpected request side effects: checks=%d, records=%d, touches=%d, enrollments=%d",
					checks, len(log.formats), log.touches, log.enrollments)
			}
			after, err := prepared.Render(now)
			if err != nil || strings.TrimSpace(after) != legacyRAW {
				t.Errorf("direct stale Prepared.Render must omit the managed URI: %v", err)
			}
		})
	}
}
