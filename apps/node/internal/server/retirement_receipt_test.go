package server

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/node/internal/addressinventory"
	"github.com/icecompany-tech/iceslab/apps/node/internal/dto"
)

type retirementReceiptPersistCore struct {
	retirementCore
	beforePersist func() error
}

func (c *retirementReceiptPersistCore) RetainInbounds(keep []string) error {
	if err := c.retirementCore.RetainInbounds(keep); err != nil {
		return err
	}
	return c.beforePersist()
}

type unverifiedUnit struct{ retirementCore }

func (*unverifiedUnit) RetirementConfirmed(context.Context) bool { return false }

const testRetirementGeneration = "a1234567-89ab-4cde-8fab-0123456789ab"

type retirementGenerationFixture struct {
	fixtureAddressInventory
	generation string
}

func (f *retirementGenerationFixture) RetirementGeneration() string { return f.generation }

func TestDaemonRetirementReceipt(t *testing.T) {
	requireDurableRevisionFS(t)
	recordFirewall(t)
	const (
		header = "X-Iceslab-Retired"
		empty  = `{"inbounds":[]}`
	)
	binding := inboundFor("xray", "xray")
	nonempty := string(entryJSON(dto.ApplyInboundsRequest{Inbounds: []dto.InboundDto{binding}}))
	post := func(s *Server, body string) *httptest.ResponseRecorder {
		s.cfg.AddressInventory = &retirementGenerationFixture{generation: testRetirementGeneration}
		out := httptest.NewRecorder()
		s.routes().ServeHTTP(out, httptest.NewRequest(http.MethodPost, "/applyInbounds", strings.NewReader(body)))
		return out
	}
	check := func(t *testing.T, out *httptest.ResponseRecorder, status int, want []string) {
		t.Helper()
		// Take the header snapshot from WriteHeader, as the HTTP client sees it.
		res := out.Result()
		if res.StatusCode != status {
			t.Fatalf("HTTP status %d, want %d", res.StatusCode, status)
		}
		if got := res.Header.Values(header); !slices.Equal(got, want) {
			t.Errorf("retirement header does not match the expected receipt (got %d values, want %d)", len(got), len(want))
		}
		var generation []string
		if len(want) != 0 {
			generation = []string{testRetirementGeneration}
		}
		if !slices.Equal(res.Header.Values("X-Iceslab-Retired-Generation"), generation) {
			t.Error("inventory generation was not tied to the retirement receipt")
		}
	}
	errorCode := func(t *testing.T, out *httptest.ResponseRecorder, code string) {
		t.Helper()
		var answer dto.ErrorResponse
		if err := json.Unmarshal(out.Body.Bytes(), &answer); err != nil || answer.Error != code {
			t.Fatalf("expected error code %s", code)
		}
	}

	for _, tc := range []struct {
		name, body          string
		failure             string
		noStore, wantHeader bool
	}{
		{name: "explicit_empty", body: empty, wantHeader: true},
		{name: "null", body: `{"inbounds":null}`},
		{name: "omitted", body: `{}`},
		{name: "nonempty", body: nonempty},
		{name: "idle_refused", body: empty, failure: "idle"},
		{name: "retain_refused", body: empty, failure: "retain"},
		{name: "no_store", body: empty, noStore: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			adapter := &retirementCore{fakeAdapter: fakeAdapter{name: "xray", engine: "xray"}}
			s := newServerWith(t, adapter)
			if !tc.noStore {
				s.cfg.InboundsStorePath = filepath.Join(t.TempDir(), "inbounds.json")
			}
			check(t, post(s, nonempty), http.StatusOK, nil)
			if s.accepted[binding.ID] != adapter {
				t.Fatal("could not seed an accepted binding")
			}
			adapter.failIdle, adapter.failRetain = tc.failure == "idle", tc.failure == "retain"
			out := post(s, tc.body)
			if tc.failure != "" {
				check(t, out, http.StatusServiceUnavailable, nil)
				errorCode(t, out, "ADAPTER_FAILED")
				return
			}
			if !tc.wantHeader {
				check(t, out, http.StatusOK, nil)
				return
			}
			check(t, out, http.StatusOK, []string{"v1"})
			var ack dto.ApplyInboundsResponse
			if err := json.Unmarshal(out.Body.Bytes(), &ack); err != nil ||
				!ack.OK || ack.Applied != 0 || ack.Skipped != 0 || len(s.accepted) != 0 || adapter.idles != 1 {
				t.Fatal("empty push did not retire the accepted binding")
			}
			st, err := readStored(s.cfg.InboundsStorePath)
			if err != nil || len(st.Inbounds) != 0 || st.AWGRetirementPending {
				t.Fatal("accepted empty push was not durably stored")
			}
		})
	}

	t.Run("unverified_unit", func(t *testing.T) {
		adapter := &unverifiedUnit{retirementCore: retirementCore{fakeAdapter: fakeAdapter{name: "hysteria", engine: "hysteria"}}}
		s := newServerWith(t, adapter)
		s.cfg.InboundsStorePath = filepath.Join(t.TempDir(), "inbounds.json")
		check(t, post(s, empty), http.StatusOK, nil)
	})

	t.Run("persist_refused", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "inbounds.json")
		adapter := &retirementReceiptPersistCore{
			retirementCore: retirementCore{fakeAdapter: fakeAdapter{name: "xray", engine: "xray"}},
			// Obstruct the write only after the initial store checks and Idle.
			beforePersist: func() error { return os.Mkdir(path, 0700) },
		}
		s := newServerWith(t, adapter)
		s.cfg.InboundsStorePath = path
		out := post(s, empty)
		check(t, out, http.StatusInternalServerError, nil)
		errorCode(t, out, "PERSIST_FAILED")
		if info, err := os.Stat(path); err != nil || !info.IsDir() || adapter.idles != 1 {
			t.Fatal("fixture did not reach the final store write after Idle")
		}
	})

	t.Run("partial_awg_receipt", func(t *testing.T) {
		x := &confirmedRosterCore{scopedAdapter{fakeAdapter: fakeAdapter{name: "xray", engine: "xray"}}}
		wg := &retirementCore{fakeAdapter: fakeAdapter{name: "amneziawg", engine: "amneziawg"}}
		s := newServerWith(t, x, wg)
		s.cfg.InboundsStorePath = filepath.Join(t.TempDir(), "inbounds.json")
		seed := dto.ApplyInboundsRequest{Inbounds: []dto.InboundDto{binding, inboundFor("amneziawg", "amneziawg")}}
		check(t, post(s, string(entryJSON(seed))), http.StatusOK, nil)

		wg.failRetain = true
		out := post(s, nonempty)
		check(t, out, http.StatusServiceUnavailable, nil)
		var partial retirementReply
		if err := json.Unmarshal(out.Body.Bytes(), &partial); err != nil || partial.Error != "AWG_RETIREMENT_PENDING" ||
			partial.RosterReceipt == "" || !slices.Equal(partial.ConfirmedInboundIDs, []string{binding.ID}) {
			t.Fatal("fixture did not issue a partial AWG retirement receipt")
		}

		out = post(s, empty)
		check(t, out, http.StatusServiceUnavailable, nil)
		errorCode(t, out, "AWG_RETIREMENT_PENDING")
	})
}

func TestDaemonRetirementGenerationBeforeSnapshot(t *testing.T) {
	requireDurableRevisionFS(t)
	recordFirewall(t)
	type inventorySource interface {
		Snapshot() (dto.AddressSnapshot, bool)
	}
	check := func(t *testing.T, source inventorySource, generation []string) {
		t.Helper()
		adapter := &retirementCore{fakeAdapter: fakeAdapter{name: "xray", engine: "xray"}}
		s := newServerWith(t, adapter)
		s.cfg.InboundsStorePath = filepath.Join(t.TempDir(), "inbounds.json")
		s.cfg.AddressInventory = source
		out := httptest.NewRecorder()
		s.routes().ServeHTTP(out, httptest.NewRequest(http.MethodPost, "/applyInbounds", strings.NewReader(`{"inbounds":[]}`)))
		res := out.Result()
		if res.StatusCode != http.StatusOK || !slices.Equal(res.Header.Values("X-Iceslab-Retired"), []string{"v1"}) {
			t.Fatal("missing full retirement receipt")
		}
		if !slices.Equal(res.Header.Values("X-Iceslab-Retired-Generation"), generation) {
			t.Fatal("unexpected generation on the retirement receipt")
		}
	}

	for _, tc := range []struct {
		name   string
		source inventorySource
	}{
		{name: "absent"},
		{name: "snapshot_only", source: &fixtureAddressInventory{}},
		{name: "nil_inventory", source: (*addressinventory.Inventory)(nil)},
		{name: "zero_value_inventory", source: &addressinventory.Inventory{}},
		{name: "empty_generation", source: &retirementGenerationFixture{}},
		{name: "zero_uuid", source: &retirementGenerationFixture{generation: uuid.Nil.String()}},
		{name: "uppercase", source: &retirementGenerationFixture{generation: strings.ToUpper(testRetirementGeneration)}},
		{name: "invalid", source: &retirementGenerationFixture{generation: "invalid-generation"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			check(t, tc.source, nil)
		})
	}

	t.Run("real_inventory_before_first_snapshot", func(t *testing.T) {
		inventory, err := addressinventory.New(uuid.NewString(), "")
		if err != nil || inventory == nil {
			t.Fatal("could not construct inventory without starting collection")
		}
		if _, ready := inventory.Snapshot(); ready {
			t.Fatal("inventory unexpectedly has a snapshot")
		}
		source, ok := any(inventory).(interface{ RetirementGeneration() string })
		if !ok {
			t.Fatal("inventory does not expose its generation")
		}
		generation := source.RetirementGeneration()
		if id, err := uuid.Parse(generation); err != nil || id == uuid.Nil || id.String() != generation {
			t.Fatal("inventory did not expose a canonical generation")
		}
		check(t, inventory, []string{generation})
		if _, ready := inventory.Snapshot(); ready {
			t.Fatal("retirement receipt unexpectedly triggered collection")
		}
	})
}
