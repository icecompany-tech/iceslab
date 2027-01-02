package app

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/mirror"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/snapshot"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/subpage"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/contract"
)

func TestSubscriptionPageRejectsLateDeviceAnswer(t *testing.T) {
	const token = "synthetic-page-owner-token"
	const controlToken = "synthetic-page-control-token"
	const credential = "internal-page-owner-credential"
	now := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)
	limit := int32(1)
	userA := uuid.MustParse("10000000-0000-4000-8000-000000000001")
	userB := uuid.MustParse("10000000-0000-4000-8000-000000000002")
	control := uuid.MustParse("10000000-0000-4000-8000-000000000003")
	settings := &snapshot.DirectSettings{
		Page:   &snapshot.PageSettings{DefaultLocale: "en", PublicHost: "public.fixture.test"},
		Public: &snapshot.PublicSettings{BrandName: "Page fixture", UpdateIntervalHours: 24},
		Full:   &snapshot.FullSettings{RequestPolicy: &snapshot.RequestPolicy{DefaultFormat: "plain", ExtendedFrames: true}, ClientFormats: true, RoutingPreset: "proxy-all"},
	}
	user := func(id uuid.UUID, username, subscriptionToken string, revokedAt *time.Time) contract.UserRecord {
		return contract.UserRecord{
			ID: id.String(), Username: username, Status: "active", TokenSHA256: pageOwnerTokenHash(subscriptionToken), RevokedAt: revokedAt,
			HwidDeviceLimit: &limit, HWID: &contract.HWIDSnapshot{Limit: &limit},
			Credentials: contract.Credentials{XrayUUID: credential},
		}
	}
	makeSnapshot := func(users ...contract.UserRecord) snapshot.Snapshot {
		return snapshot.Snapshot{DirectSettings: settings, DirectHosts: []snapshot.DirectHost{}, Users: users}
	}
	allowed := func(context.Context, devicePayload) (contract.HWIDCheck, error) {
		return contract.HWIDCheck{Status: "allowed", Active: 1, Limit: &limit}, nil
	}
	newHandler := func(m *mirror.Mirror, check deviceLookup) subscriptionHTTP {
		return subscriptionHTTP{
			devices: newDevicePatterns(), held: m, queue: new(publicRequestLog), clock: kernel.FixedClock(now),
			prefix: "/join", origin: "https://fallback.fixture.test", check: check,
		}
	}
	serve := func(h subscriptionHTTP, api bool) *httptest.ResponseRecorder {
		path := "/join/" + token
		if api {
			path = publicPagePath + token
		}
		r := httptest.NewRequest(http.MethodGet, path, nil)
		r.Header.Set("Accept", "text/html")
		r.Header.Set("X-Hwid", "unknown-device")
		w := httptest.NewRecorder()
		if api {
			h.servePageAPI(w, r)
		} else {
			h.ServeHTTP(w, r)
		}
		return w
	}
	assertActive := func(w *httptest.ResponseRecorder, api bool) {
		t.Helper()
		if w.Code != http.StatusOK || strings.Contains(w.Body.String(), credential) {
			t.Fatal("active page was not served without private credentials")
		}
		if api {
			var view subpage.View
			if err := json.Unmarshal(w.Body.Bytes(), &view); err != nil || view.User.Username != "owner-a" || view.SubURL == "" {
				t.Fatal("page JSON did not contain the active owner")
			}
			return
		}
		if !strings.Contains(w.Body.String(), "owner-a") {
			t.Fatal("HTML page did not contain the active owner")
		}
	}
	assertMissing := func(w *httptest.ResponseRecorder, api bool) {
		t.Helper()
		if w.Code != http.StatusNotFound || strings.Contains(w.Body.String(), "owner-a") || strings.Contains(w.Body.String(), "owner-b") || strings.Contains(w.Body.String(), token) || strings.Contains(w.Body.String(), credential) {
			t.Fatal("missing page disclosed subscription data")
		}
		if api {
			var data missingPageData
			if err := json.Unmarshal(w.Body.Bytes(), &data); err != nil || data.Error != "NOT_FOUND" {
				t.Fatal("missing page returned an unexpected JSON error")
			}
		}
	}

	// Positive control: an active page is valid before the late-answer race.
	for _, api := range []bool{false, true} {
		m := mirror.New(kernel.FixedClock(now))
		if err := m.Apply("initial", makeSnapshot(user(userA, "owner-a", token, nil)), nil); err != nil {
			t.Fatal(err)
		}
		assertActive(serve(newHandler(m, allowed), api), api)
	}

	runLate := func(name string, next snapshot.Snapshot, assert func(*httptest.ResponseRecorder, bool)) {
		for _, api := range []bool{false, true} {
			m := mirror.New(kernel.FixedClock(now))
			if err := m.Apply("initial", makeSnapshot(user(userA, "owner-a", token, nil)), nil); err != nil {
				t.Fatal(err)
			}
			checks := 0
			h := newHandler(m, func(context.Context, devicePayload) (contract.HWIDCheck, error) {
				checks++
				if checks != 1 {
					t.Fatal(name, ": device check called more than once")
				}
				if err := m.Apply(name, next, nil); err != nil {
					t.Fatal(err)
				}
				return contract.HWIDCheck{Status: "allowed", Active: 1, Limit: &limit}, nil
			})
			w := serve(h, api)
			if checks != 1 {
				t.Fatal(name, ": device check was not called exactly once")
			}
			assert(w, api)
		}
	}

	// Replacing only an unrelated record must not invalidate the active owner.
	runLate("control-update", makeSnapshot(user(userA, "owner-a", token, nil), user(control, "control-new", controlToken, nil)), assertActive)
	runLate("owner changed with the same token hash", makeSnapshot(user(userB, "owner-b", token, nil)), assertMissing)
	runLate("owner disappeared", makeSnapshot(), assertMissing)

	// A revocation of the same owner is a stopped page, never a link-bearing page.
	revokedAt := now
	revoked := user(userA, "owner-a", token, &revokedAt)
	runLate("revoked", makeSnapshot(revoked), func(w *httptest.ResponseRecorder, api bool) {
		if w.Code != http.StatusForbidden || strings.Contains(w.Body.String(), token) || strings.Contains(w.Body.String(), credential) {
			t.Fatal("revoked page exposed a subscription link or credential")
		}
		if api {
			var view subpage.View
			if err := json.Unmarshal(w.Body.Bytes(), &view); err != nil || view.SubURL != "" || view.User.Status != "revoked" {
				t.Fatal("revoked page JSON contained an active link")
			}
		}
	})
}

func pageOwnerTokenHash(token string) string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(token)))
}
