package app

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/mirror"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/render"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/snapshot"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/contract"
)

func TestSubscriptionRejectsLateDeviceAnswer(t *testing.T) {
	const (
		tokenA = "owner-change-token-a"
		tokenB = "owner-change-token-b"
		phone  = "owner-change-phone"
		laptop = "owner-change-laptop"
	)
	clock := kernel.FixedClock(time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC))
	userA := uuid.MustParse("20000000-0000-4000-8000-000000000001")
	userB := uuid.MustParse("20000000-0000-4000-8000-000000000002")
	userC := uuid.MustParse("20000000-0000-4000-8000-000000000003")
	hashA := ownerChangeTokenHash(tokenA)
	hashB := ownerChangeTokenHash(tokenB)
	hashUnused := ownerChangeTokenHash("owner-change-unused")
	initial := ownerChangeSnapshot(
		ownerChangeUser(userA, hashA, phone, nil),
		ownerChangeUser(userB, hashB, phone, nil),
		"initial.example", "Initial",
	)

	newMirror := func(t *testing.T, start, next snapshot.Snapshot, wantOwner uuid.UUID, wantHWID string) (*subscriptionHTTP, *publicRequestLog, *int) {
		t.Helper()
		h := mirror.New(clock)
		if err := h.Apply("initial", start, nil); err != nil {
			t.Fatal("apply initial owner-change snapshot")
		}
		log := new(publicRequestLog)
		checks := 0
		service := &subscriptionHTTP{
			devices: newDevicePatterns(), held: h, queue: log, clock: clock,
			check: func(_ context.Context, p devicePayload) (contract.HWIDCheck, error) {
				checks++
				if p.UserID != wantOwner || p.HWID != wantHWID {
					t.Fatal("unexpected late device check")
				}
				if err := h.Apply("late-owner-change", next, nil); err != nil {
					t.Fatal("apply owner-change snapshot during device check")
				}
				limit := int32(1)
				return contract.HWIDCheck{Status: "allowed", Active: 1, Limit: &limit}, nil
			},
		}
		return service, log, &checks
	}
	get := func(h *subscriptionHTTP, token, hwid string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodGet, "/sub/"+token+"/raw", nil)
		r.Header.Set("X-Hwid", hwid)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
	expectRaw := func(t *testing.T, w *httptest.ResponseRecorder, user uuid.UUID, host, name string) {
		t.Helper()
		want := ownerChangeRaw(user, host, name)
		if w.Code != http.StatusOK || strings.TrimSpace(w.Body.String()) != want {
			t.Fatalf("unexpected owner RAW response: status=%d", w.Code)
		}
	}
	assertNoOwnerFile := func(t *testing.T, w *httptest.ResponseRecorder, owners ...uuid.UUID) {
		t.Helper()
		if w.Code == http.StatusOK {
			t.Fatal("late answer returned a subscription file")
		}
		body := w.Body.String()
		for _, owner := range owners {
			if strings.Contains(body, owner.String()) {
				t.Fatal("late answer exposed an owner credential")
			}
		}
	}

	t.Run("owner changes during check", func(t *testing.T) {
		next := ownerChangeSnapshot(
			ownerChangeUser(userB, hashA, laptop, nil),
			ownerChangeUser(userC, hashB, phone, nil),
			"changed.example", "Changed",
		)
		h, log, checks := newMirror(t, initial, next, userA, laptop)
		before := get(h, tokenA, phone)
		expectRaw(t, before, userA, "initial.example", "Initial")
		if len(log.formats) != 1 || log.touches != 1 || log.enrollments != 0 {
			t.Fatal("initial owner request did not produce exactly one touch")
		}
		w := get(h, tokenA, laptop)
		assertNoOwnerFile(t, w, userA, userB)
		if w.Code != http.StatusNotFound || len(log.formats) != 1 || log.touches != 1 || log.enrollments != 0 || *checks != 1 {
			t.Fatal("owner-change late answer changed history or repeated the device check")
		}
		expectRaw(t, get(h, tokenA, laptop), userB, "changed.example", "Changed")
		if *checks != 1 {
			t.Fatal("new owner request repeated the completed device check")
		}
		expectRaw(t, get(h, tokenB, phone), userC, "changed.example", "Changed")
	})

	t.Run("token disappears during check", func(t *testing.T) {
		next := ownerChangeSnapshot(
			ownerChangeUser(userB, hashUnused, laptop, nil),
			ownerChangeUser(userC, hashB, phone, nil),
			"token-gone.example", "Token Gone",
		)
		h, log, checks := newMirror(t, initial, next, userA, laptop)
		w := get(h, tokenA, laptop)
		assertNoOwnerFile(t, w, userA, userB)
		if w.Code != http.StatusNotFound || len(log.formats) != 0 || *checks != 1 {
			t.Fatal("missing token late answer was not an isolated 404")
		}
		expectRaw(t, get(h, tokenB, phone), userC, "token-gone.example", "Token Gone")
		if *checks != 1 {
			t.Fatal("unrelated owner update repeated the missing-token check")
		}
	})

	t.Run("revoked during check", func(t *testing.T) {
		revokedAt := clock.Now()
		next := ownerChangeSnapshot(
			ownerChangeUser(userA, hashA, laptop, &revokedAt),
			ownerChangeUser(userC, hashB, phone, nil),
			"revoked.example", "Revoked",
		)
		h, log, checks := newMirror(t, initial, next, userA, laptop)
		w := get(h, tokenA, laptop)
		if w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), "REVOKED") || strings.Contains(w.Body.String(), userA.String()) || len(log.formats) != 0 || *checks != 1 {
			t.Fatal("revoked late answer exposed a file or changed history")
		}
		expectRaw(t, get(h, tokenB, phone), userC, "revoked.example", "Revoked")
		if *checks != 1 {
			t.Fatal("unrelated owner update repeated the revoked check")
		}
	})

	t.Run("late allowed preserves prepared access decision", func(t *testing.T) {
		expiredAt := clock.Now().Add(-time.Minute)
		for _, tc := range []struct {
			name   string
			status string
			expire *time.Time
			reason string
		}{
			{name: "disabled", status: "disabled", reason: "DISABLED"},
			{name: "limited", status: "limited", reason: "LIMITED"},
			{name: "expired", status: "active", expire: &expiredAt, reason: "EXPIRED"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				start := ownerChangeSnapshot(
					ownerChangeUserState(userA, hashA, phone, "active", nil, nil),
					ownerChangeUser(userB, hashB, phone, nil),
					"prepared.example", "Prepared",
				)
				next := ownerChangeSnapshot(
					ownerChangeUserState(userA, hashA, laptop, tc.status, tc.expire, nil),
					ownerChangeUser(userB, hashB, phone, nil),
					"late.example", "Late",
				)
				h, log, checks := newMirror(t, start, next, userA, laptop)
				w := get(h, tokenA, laptop)
				if w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), tc.reason) || strings.Contains(w.Body.String(), userA.String()) || len(log.formats) != 0 || *checks != 1 {
					t.Fatal("late allowed answer replaced the prepared access decision")
				}
			})
		}
	})

	t.Run("active snapshot does not cancel old prepared denial", func(t *testing.T) {
		start := ownerChangeSnapshot(
			ownerChangeUserState(userA, hashA, phone, "disabled", nil, nil),
			ownerChangeUser(userB, hashB, phone, nil),
			"denied.example", "Denied",
		)
		next := ownerChangeSnapshot(
			ownerChangeUserState(userA, hashA, laptop, "active", nil, nil),
			ownerChangeUser(userB, hashB, phone, nil),
			"active.example", "Active",
		)
		h, log, checks := newMirror(t, start, next, userA, laptop)
		w := get(h, tokenA, laptop)
		if w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), "DISABLED") || strings.Contains(w.Body.String(), userA.String()) || len(log.formats) != 0 || *checks != 1 {
			t.Fatal("new active snapshot cancelled the old prepared denial")
		}
	})
}

func ownerChangeTokenHash(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

func ownerChangeUser(id uuid.UUID, tokenHash, hwid string, revokedAt *time.Time) contract.UserRecord {
	return ownerChangeUserState(id, tokenHash, hwid, "active", nil, revokedAt)
}

func ownerChangeUserState(id uuid.UUID, tokenHash, hwid, status string, expireAt, revokedAt *time.Time) contract.UserRecord {
	limit := int32(1)
	return contract.UserRecord{
		ID: id.String(), ShortID: id.String()[:8], Username: id.String()[:8], TokenSHA256: tokenHash,
		Status: status, ExpireAt: expireAt, RevokedAt: revokedAt, HwidDeviceLimit: &limit,
		HWID:             &contract.HWIDSnapshot{Limit: &limit, DeviceHashes: []string{contract.HWIDDeviceHash(id, hwid)}},
		EnabledProtocols: []string{"xray"}, SquadIDs: []string{"owner-change-squad"},
		Credentials: contract.Credentials{XrayUUID: id.String()},
	}
}

func ownerChangeSnapshot(first, second contract.UserRecord, host, name string) snapshot.Snapshot {
	return snapshot.Snapshot{
		BuiltAt:        time.Date(2027, 1, 1, 11, 59, 0, 0, time.UTC),
		Users:          []contract.UserRecord{first, second},
		Squads:         []contract.SquadRecord{{ID: "owner-change-squad", HostGrant: &contract.SquadHostGrant{ProfileIDs: []string{"owner-change-profile"}, HostIDs: []string{"owner-change-host"}}}},
		DirectHosts:    []snapshot.DirectHost{{ID: "owner-change-host", ProfileID: "owner-change-profile", Kind: "vless", Link: render.RealityLink{Host: host, Port: 443, Name: name, SecurityLayer: "none"}}},
		DirectSettings: &snapshot.DirectSettings{Full: &snapshot.FullSettings{ClientFormats: true, RoutingPreset: "proxy-all"}, Public: &snapshot.PublicSettings{BrandName: "Owner change", UpdateIntervalHours: 24}},
	}
}

func ownerChangeRaw(owner uuid.UUID, host, name string) string {
	return "vless://" + owner.String() + "@" + host + ":443?type=raw&security=none&encryption=none&flow=xtls-rprx-vision#" + render.EncodeURIComponent(name)
}
