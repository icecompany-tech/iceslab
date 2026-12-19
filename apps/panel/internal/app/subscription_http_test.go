package app

import (
	"context"
	"crypto/sha256"
	"fmt"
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
)

type publicRequestLog struct {
	formats              []string
	touches, enrollments int
}

func (l *publicRequestLog) Record(_ uuid.UUID, format, _ string, _ *string) {
	l.formats = append(l.formats, format)
}
func (l *publicRequestLog) Touch(uuid.UUID, string, string)          { l.touches++ }
func (l *publicRequestLog) Enroll(uuid.UUID, string, string, string) { l.enrollments++ }

func TestPublicSubscriptionHistoryAndDevices(t *testing.T) {
	const token = "fixture-public-token"
	clock := kernel.FixedClock(time.Date(2026, 12, 4, 0, 0, 0, 0, time.UTC))
	id := uuid.New()
	limit := int32(1)
	u := contract.UserRecord{ID: id.String(), Username: "fixture", TokenSHA256: fmt.Sprintf("%x", sha256.Sum256([]byte(token))), Status: "active", HWID: &contract.HWIDSnapshot{Limit: &limit, DeviceHashes: []string{contract.HWIDDeviceHash(id, "known")}}}
	s := snapshot.Snapshot{Users: []contract.UserRecord{u}, DirectHosts: []snapshot.DirectHost{}, DirectSettings: &snapshot.DirectSettings{Full: &snapshot.FullSettings{ClientFormats: true, RoutingPreset: "proxy-all"}, Public: &snapshot.PublicSettings{BrandName: "QA", UpdateIntervalHours: 24}}}
	m := mirror.New(clock)
	install := func() {
		t.Helper()
		if err := m.Apply("current", s, nil); err != nil {
			t.Fatal(err)
		}
	}
	install()
	log := new(publicRequestLog)
	h := subscriptionHTTP{devices: newDevicePatterns(), held: m, queue: log, clock: clock, check: func(_ context.Context, p devicePayload) (contract.HWIDCheck, error) {
		switch p.HWID {
		case "denied":
			return contract.HWIDCheck{Status: "denied", Active: 1, Limit: &limit}, nil
		case "offline":
			return contract.HWIDCheck{}, errDeviceOffline
		default:
			t.Fatalf("unexpected online lookup for %q", p.HWID)
			return contract.HWIDCheck{}, nil
		}
	}}
	get := func(path, device string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("GET", path, nil)
		r.Header.Set("X-Hwid", device)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
	path := "/sub/" + token
	if w := get(path+"/raw", "known"); w.Code != 200 || w.Body.Len() != 0 || w.Header().Get("X-Hwid-Active") != "1/1" {
		t.Fatalf("empty file: %d %q", w.Code, w.Body)
	}
	if w := get(path+"/raw?protocols=amneziawg", ""); w.Code != 404 || !strings.Contains(w.Body.String(), "SUBSCRIPTION_PROTOCOL_EMPTY") || w.Header().Get("Profile-Update-Interval") != "24" {
		t.Fatalf("narrowed raw: %d %q", w.Code, w.Body)
	}
	if w := get(path+"/clash?protocols=xray&dl=1", ""); w.Code != 200 || !strings.HasPrefix(w.Body.String(), "# ") || w.Header().Get("Content-Type") != "text/plain; charset=utf-8" || w.Header().Get("Content-Disposition") != "" {
		t.Fatalf("comment instead of config: %d %q", w.Code, w.Body)
	}
	if w := get(path+"/raw", "denied"); w.Code != 403 || !strings.Contains(w.Body.String(), "HWID_LIMIT") {
		t.Fatalf("quota: %d %q", w.Code, w.Body)
	}
	if w := get("/sub/missing-token/raw", ""); w.Code != 404 || w.Header().Get("X-Hwid-Active") != "" {
		t.Fatal("missing subscription", w.Code)
	}
	if w := get(path+"/raw?template=invalid", "known"); w.Code != 400 {
		t.Fatal("invalid template", w.Code)
	}
	if w := get(path+"/raw", "offline"); w.Code != 200 {
		t.Fatal("offline enrollment", w.Code)
	}
	revoked := clock.Now()
	s.Users[0].RevokedAt = &revoked
	install()
	if w := get(path+"/raw", "known"); w.Code != 403 || !strings.Contains(w.Body.String(), "REVOKED") {
		t.Fatalf("revoked: %d %q", w.Code, w.Body)
	}
	if !slices.Equal(log.formats, []string{"raw", "raw", "clash", "raw"}) || log.touches != 2 || log.enrollments != 1 {
		t.Fatalf("fetches %v touches %d enrollments %d", log.formats, log.touches, log.enrollments)
	}
}
