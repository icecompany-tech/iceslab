package app

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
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

func TestSubscriptionHWIDReplacementStaysAuthoritative(t *testing.T) {
	const (
		tokenA      = "fixture-replacement-token-a"
		tokenB      = "fixture-replacement-token-b"
		phone       = "known-phone-a"
		laptop      = "replacement-laptop-a"
		newHWID     = "new-phone-a"
		offlineHWID = "offline-phone-a"
		foreignHWID = "foreign-error-a"
	)
	clock := kernel.FixedClock(time.Date(2026, 12, 4, 0, 0, 0, 0, time.UTC))
	userA := uuid.MustParse("10000000-0000-4000-8000-000000000001")
	userB := uuid.MustParse("10000000-0000-4000-8000-000000000002")
	limit := int32(1)
	publicSettings := func(brand string) *snapshot.DirectSettings {
		return &snapshot.DirectSettings{
			Full:   &snapshot.FullSettings{ClientFormats: true, RoutingPreset: "proxy-all"},
			Public: &snapshot.PublicSettings{BrandName: brand, UpdateIntervalHours: 24},
		}
	}
	user := func(id uuid.UUID, token, hwid string, revokedAt *time.Time) contract.UserRecord {
		tokenHash := sha256.Sum256([]byte(token))
		return contract.UserRecord{
			ID: id.String(), ShortID: id.String()[:8], Username: id.String()[:8],
			TokenSHA256: hex.EncodeToString(tokenHash[:]), Status: "active", RevokedAt: revokedAt,
			HwidDeviceLimit: &limit, HWID: &contract.HWIDSnapshot{Limit: &limit, DeviceHashes: []string{contract.HWIDDeviceHash(id, hwid)}},
			EnabledProtocols: []string{"xray"}, SquadIDs: []string{"replacement-squad"},
			Credentials: contract.Credentials{XrayUUID: id.String()},
		}
	}
	makeSnapshot := func(ahwid, brand string, builtAt time.Time, revokedAt *time.Time) snapshot.Snapshot {
		if builtAt.After(clock.Now()) {
			t.Fatal("replacement snapshot is from the future")
		}
		return snapshot.Snapshot{
			BuiltAt:        builtAt,
			Users:          []contract.UserRecord{user(userA, tokenA, ahwid, revokedAt), user(userB, tokenB, phone, nil)},
			Squads:         []contract.SquadRecord{{ID: "replacement-squad", HostGrant: &contract.SquadHostGrant{ProfileIDs: []string{"replacement-profile"}, HostIDs: []string{"replacement-host"}}}},
			DirectHosts:    []snapshot.DirectHost{{ID: "replacement-host", ProfileID: "replacement-profile", Kind: "vless", Link: render.RealityLink{Host: "direct.example", Port: 443, Name: "Replacement", SecurityLayer: "none"}}},
			DirectSettings: publicSettings(brand),
		}
	}
	current := makeSnapshot(phone, "initial", clock.Now().Add(-3*time.Minute), nil)
	m := mirror.New(clock)
	if err := m.Apply("initial", current, nil); err != nil {
		t.Fatal("apply initial replacement snapshot")
	}
	queue := new(publicRequestLog)
	var lookupCalls []string
	offlinePhone := false
	phoneReclaimAllowed := false
	laptopAfterLateDenied := false
	foreignErr := errors.New("unrelated authority failure")
	h := subscriptionHTTP{
		devices: newDevicePatterns(), held: m, queue: queue, clock: clock,
		check: func(_ context.Context, p devicePayload) (contract.HWIDCheck, error) {
			lookupCalls = append(lookupCalls, p.HWID)
			switch p.HWID {
			case laptop:
				if laptopAfterLateDenied {
					return contract.HWIDCheck{Status: "denied", Active: 1, Limit: &limit}, nil
				}
				return contract.HWIDCheck{Status: "allowed", Active: 1, Limit: &limit, Touched: true}, nil
			case phone:
				if offlinePhone {
					return contract.HWIDCheck{}, errDeviceOffline
				}
				if phoneReclaimAllowed {
					return contract.HWIDCheck{Status: "allowed", Active: 1, Limit: &limit}, nil
				}
				return contract.HWIDCheck{Status: "denied", Active: 1, Limit: &limit}, nil
			case newHWID:
				return contract.HWIDCheck{Status: "denied", Active: 1, Limit: &limit}, nil
			case offlineHWID:
				return contract.HWIDCheck{}, errDeviceOffline
			case foreignHWID:
				return contract.HWIDCheck{}, foreignErr
			default:
				t.Fatal("unexpected HWID authority lookup")
				return contract.HWIDCheck{}, nil
			}
		},
	}
	get := func(token, hwid string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodGet, "/sub/"+token+"/raw", nil)
		r.Header.Set("X-Hwid", hwid)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
	wantFile := "vless://" + userA.String() + "@direct.example:443?type=raw&security=none&encryption=none&flow=xtls-rprx-vision#Replacement"
	wantFileB := "vless://" + userB.String() + "@direct.example:443?type=raw&security=none&encryption=none&flow=xtls-rprx-vision#Replacement"
	if w := get(tokenA, phone); w.Code != http.StatusOK || strings.TrimSpace(w.Body.String()) != wantFile || len(lookupCalls) != 0 {
		t.Fatal("known user A phone was not served locally")
	}
	if w := get(tokenB, phone); w.Code != http.StatusOK || strings.TrimSpace(w.Body.String()) == "" || len(lookupCalls) != 0 {
		t.Fatal("known user B phone unexpectedly queried the authority")
	}
	if w := get(tokenA, laptop); w.Code != http.StatusOK || w.Header().Get("X-Hwid-Active") != "1/1" || strings.TrimSpace(w.Body.String()) != wantFile || !slices.Equal(lookupCalls, []string{laptop}) {
		t.Fatal("replacement laptop did not take the API allowed path")
	}
	if w := get(tokenB, phone); w.Code != http.StatusOK || w.Header().Get("X-Hwid-Active") != "1/1" || strings.TrimSpace(w.Body.String()) != wantFileB || !slices.Equal(lookupCalls, []string{laptop}) {
		t.Fatal("known user B phone was not served locally after A replacement")
	}
	stale := get(tokenA, phone)
	if stale.Code == http.StatusOK && strings.TrimSpace(stale.Body.String()) == wantFile {
		t.Fatal("stale phone received the old owner's file after API replacement")
	}
	if stale.Code == http.StatusOK {
		t.Fatal("stale phone unexpectedly received HTTP 200 after API replacement")
	}
	if stale.Code != http.StatusForbidden {
		t.Fatal("stale phone did not receive HTTP 403 after API replacement")
	}
	if !strings.Contains(stale.Body.String(), "HWID_LIMIT") {
		t.Fatal("stale phone refusal did not report HWID_LIMIT")
	}
	if !slices.Equal(lookupCalls, []string{laptop, phone}) {
		t.Fatal("stale phone was not rechecked by the authority")
	}

	unrelated := makeSnapshot(phone, "unrelated", clock.Now().Add(-2*time.Minute), nil)
	if err := m.Apply("unrelated", unrelated, nil); err != nil {
		t.Fatal("apply unrelated replacement snapshot")
	}
	secondStale := get(tokenA, phone)
	if secondStale.Code == http.StatusOK && strings.TrimSpace(secondStale.Body.String()) == wantFile {
		t.Fatal("unrelated snapshot restored the replaced phone")
	}
	if secondStale.Code == http.StatusOK {
		t.Fatal("unrelated snapshot returned HTTP 200 for the replaced phone")
	}
	if secondStale.Code != http.StatusForbidden || !strings.Contains(secondStale.Body.String(), "HWID_LIMIT") {
		t.Fatal("unrelated snapshot did not preserve the HWID_LIMIT refusal")
	}
	if !slices.Equal(lookupCalls, []string{laptop, phone, phone}) {
		t.Fatal("phone was not rechecked after the unrelated snapshot")
	}

	touchesBeforeOfflineKnown := queue.touches
	enrollmentsBeforeOfflineKnown := queue.enrollments
	if w := get(tokenA, offlineHWID); w.Code != http.StatusOK || w.Header().Get("X-Hwid-Active") != "1/1" || strings.TrimSpace(w.Body.String()) != wantFile || !slices.Equal(lookupCalls, []string{laptop, phone, phone, offlineHWID}) {
		t.Fatal("offline authority fallback did not preserve the file")
	}
	if queue.touches != touchesBeforeOfflineKnown || queue.enrollments != enrollmentsBeforeOfflineKnown+1 {
		t.Fatal("offline authority fallback was not recorded as one enrollment")
	}
	offlinePhone = true
	if w := get(tokenA, phone); w.Code != http.StatusOK || w.Header().Get("X-Hwid-Active") != "1/1" || strings.TrimSpace(w.Body.String()) != wantFile || !slices.Equal(lookupCalls, []string{laptop, phone, phone, offlineHWID, phone}) {
		offlinePhone = false
		t.Fatal("old known phone did not survive the offline authority check")
	}
	offlinePhone = false
	if queue.touches != touchesBeforeOfflineKnown+1 || queue.enrollments != enrollmentsBeforeOfflineKnown+1 {
		t.Fatal("old known phone did not Touch without a second Enroll")
	}

	fresh := makeSnapshot(laptop, "fresh-replacement", clock.Now().Add(-time.Minute), nil)
	if err := m.Apply("fresh-replacement", fresh, nil); err != nil {
		t.Fatal("apply fresh replacement snapshot")
	}
	if w := get(tokenA, laptop); w.Code != http.StatusOK || w.Header().Get("X-Hwid-Active") != "1/1" || strings.TrimSpace(w.Body.String()) != wantFile || !slices.Equal(lookupCalls, []string{laptop, phone, phone, offlineHWID, phone}) {
		t.Fatal("fresh laptop was not served locally")
	}
	if w := get(tokenA, newHWID); w.Code != http.StatusForbidden || w.Header().Get("X-Hwid-Active") != "1/1" || !strings.Contains(w.Body.String(), "HWID_LIMIT") {
		t.Fatal("new phone was not denied after fresh replacement snapshot")
	}
	if len(lookupCalls) != 6 || lookupCalls[5] != newHWID {
		t.Fatal("fresh new phone did not use the authority exactly once")
	}
	if w := get(tokenA, foreignHWID); w.Code != http.StatusServiceUnavailable || strings.Contains(w.Body.String(), wantFile) || len(lookupCalls) != 7 {
		t.Fatal("unrelated authority error was converted into access")
	}
	phoneReclaimAllowed = true
	if w := get(tokenA, phone); w.Code != http.StatusOK || w.Header().Get("X-Hwid-Active") != "1/1" || strings.TrimSpace(w.Body.String()) != wantFile || !slices.Equal(lookupCalls, []string{laptop, phone, phone, offlineHWID, phone, newHWID, foreignHWID, phone}) {
		phoneReclaimAllowed = false
		t.Fatal("deleted laptop did not let the API reclaim the phone slot")
	}
	phoneReclaimAllowed = false
	late := makeSnapshot(laptop, "late-laptop", clock.Now().Add(-30*time.Second), nil)
	if err := m.Apply("late-laptop", late, nil); err != nil {
		t.Fatal("apply delayed laptop snapshot")
	}
	laptopAfterLateDenied = true
	lateLaptop := get(tokenA, laptop)
	if lateLaptop.Code == http.StatusOK && strings.TrimSpace(lateLaptop.Body.String()) == wantFile {
		t.Fatal("delayed laptop snapshot returned the old owner's file")
	}
	if lateLaptop.Code == http.StatusOK {
		t.Fatal("delayed laptop snapshot returned HTTP 200 after API denial")
	}
	if lateLaptop.Code != http.StatusForbidden || !strings.Contains(lateLaptop.Body.String(), "HWID_LIMIT") {
		t.Fatal("delayed laptop snapshot did not produce a strict HWID_LIMIT refusal")
	}
	if !slices.Equal(lookupCalls, []string{laptop, phone, phone, offlineHWID, phone, newHWID, foreignHWID, phone, laptop}) {
		t.Fatal("delayed laptop was not rechecked by the authority")
	}
	if w := get(tokenB, phone); w.Code != http.StatusOK || w.Header().Get("X-Hwid-Active") != "1/1" || strings.TrimSpace(w.Body.String()) != wantFileB || len(lookupCalls) != 9 {
		t.Fatal("delayed laptop snapshot affected the known control user")
	}

	revokedAt := clock.Now()
	revoked := makeSnapshot(laptop, "revoked", clock.Now(), &revokedAt)
	if err := m.Apply("revoked", revoked, nil); err != nil {
		t.Fatal("apply revoked replacement snapshot")
	}
	if w := get(tokenA, laptop); w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), "REVOKED") || len(lookupCalls) != 9 {
		t.Fatal("revoked token was allowed or queried through the authority")
	}
}
