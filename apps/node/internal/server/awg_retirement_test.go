package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"testing"

	"github.com/icecompany-tech/iceslab/apps/node/internal/core"
	"github.com/icecompany-tech/iceslab/apps/node/internal/dto"
)

type retirementCore struct {
	fakeAdapter
	idles                int
	kept                 []string
	failIdle, failRetain bool
}

func (c *retirementCore) Idle(context.Context) error {
	c.idles++
	if c.failIdle {
		return errors.New("simulated device stop failure")
	}
	return nil
}

func (c *retirementCore) RetainInbounds(keep []string) error {
	c.kept = slices.Clone(keep)
	if c.failRetain {
		return errors.New("simulated durable state failure")
	}
	return nil
}

func applyRetirementPush(t *testing.T, s *Server, inbounds []dto.InboundDto, status int) {
	t.Helper()
	payload, err := json.Marshal(dto.ApplyInboundsRequest{Inbounds: inbounds})
	if err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRecorder()
	s.routes().ServeHTTP(r, httptest.NewRequest(http.MethodPost, "/applyInbounds", bytes.NewReader(payload)))
	if r.Code != status {
		t.Fatalf("status %d, want %d: %s", r.Code, status, r.Body.String())
	}
	if status == http.StatusServiceUnavailable {
		var out dto.ErrorResponse
		if err := json.Unmarshal(r.Body.Bytes(), &out); err != nil || out.Error != "AWG_RETIREMENT_PENDING" {
			t.Fatalf("unexpected refusal: %v, %s", err, out.Error)
		}
	}
}

func TestApplyInboundsRetriesAWGRetirement(t *testing.T) {
	requireDurableRevisionFS(t)
	first := inboundFor("amneziawg", "amneziawg")
	second := first
	second.ID, second.Port = "second", first.Port+1
	for _, tc := range []struct {
		name     string
		keep     []dto.InboundDto
		failIdle bool
	}{
		{"idle last binding", nil, true},
		{"retain last binding", nil, false},
		{"retain one generation", []dto.InboundDto{second}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := &retirementCore{fakeAdapter: fakeAdapter{name: "amneziawg", engine: "amneziawg"}}
			s := newServerWith(t, c)
			path := filepath.Join(t.TempDir(), "inbounds.json")
			s.cfg.InboundsStorePath = path
			applyRetirementPush(t, s, []dto.InboundDto{first, second}, 200)
			c.failIdle, c.failRetain = tc.failIdle, !tc.failIdle
			applyRetirementPush(t, s, tc.keep, 503)
			st, err := readStored(path)
			if err != nil || !st.AWGRetirementPending || len(st.Inbounds) != len(tc.keep) || s.isIdle(c) {
				t.Fatalf("retirement state: pending=%v, kept=%d, idle=%v, err=%v", st.AWGRetirementPending, len(st.Inbounds), s.isIdle(c), err)
			}
			c.failIdle, c.failRetain = false, false
			applyRetirementPush(t, s, tc.keep, 200)
			st, err = readStored(path)
			if err != nil || st.AWGRetirementPending || len(st.Inbounds) != len(tc.keep) || len(c.kept) != len(tc.keep) {
				t.Fatalf("retry: pending=%v, stored=%d, kept=%v, err=%v", st.AWGRetirementPending, len(st.Inbounds), c.kept, err)
			}
			if len(tc.keep) > 0 && (c.kept[0] != second.ID || s.accepted[second.ID] != c) {
				t.Fatal("surviving binding not restored")
			}
		})
	}
}

func TestEmptyAWGRetirementRestoresAfterRestart(t *testing.T) {
	requireDurableRevisionFS(t)
	path := filepath.Join(t.TempDir(), "inbounds.json")
	c := &retirementCore{fakeAdapter: fakeAdapter{name: "amneziawg", engine: "amneziawg"}, failIdle: true}
	start := func(adapter core.CoreAdapter) *Server {
		s := newServerWith(t, adapter)
		s.cfg.InboundsStorePath = path
		return s
	}
	applyRetirementPush(t, start(c), nil, 503)
	original, err := readStored(path)
	if err != nil || !original.AWGRetirementPending {
		t.Fatal("missing retirement marker", err)
	}
	original.DnsByCore = map[string]json.RawMessage{"xray@xray": json.RawMessage(`{"servers":[]}`)}
	original.PolicyByCore = map[string]json.RawMessage{"xray@xray": json.RawMessage("null")}
	if err = writeStored(path, original); err != nil {
		t.Fatal(err)
	}
	original, err = readStored(path)
	if err != nil {
		t.Fatal(err)
	}
	absent := start(core.NewAbsent("amneziawg", "amneziawg"))
	absent.restoreFromStore(context.Background())
	onDisk, err := readStored(path)
	if err != nil || !reflect.DeepEqual(onDisk, original) {
		t.Fatal("unconfirmed boot modified saved state", err)
	}
	c.failIdle = false
	restored := start(c)
	restored.restoreFromStore(context.Background())
	onDisk, err = readStored(path)
	original.AWGRetirementPending = false
	if err != nil || c.idles != 2 || !reflect.DeepEqual(onDisk, original) {
		t.Fatal("boot did not finish just the pending removal", err, c.idles)
	}
	restored.restoreFromStore(context.Background())
	if c.idles != 2 {
		t.Fatal("completed empty push replayed again")
	}
}

type interruptedRetirementCore struct{ retirementCore }

func (*interruptedRetirementCore) RetainInbounds([]string) error {
	// The outer HTTP handler has not yet persisted its result.
	os.Exit(77)
	return nil
}

func TestAWGWithdrawalSurvivesInterruptedPush(t *testing.T) {
	requireDurableRevisionFS(t)
	first := inboundFor("amneziawg", "amneziawg")
	second := first
	second.ID, second.Port = "second", first.Port+1
	if path := os.Getenv("ICESLAB_TEST_AWG_INTERRUPTED_STORE"); path != "" {
		c := &interruptedRetirementCore{retirementCore: retirementCore{fakeAdapter: fakeAdapter{name: "amneziawg", engine: "amneziawg"}}}
		s := newServerWith(t, c)
		s.cfg.InboundsStorePath = path
		var keep []dto.InboundDto
		if os.Getenv("ICESLAB_TEST_AWG_INTERRUPTED_KEEP") == "one" {
			keep = []dto.InboundDto{second}
		}
		applyRetirementPush(t, s, keep, 200)
		t.Fatal("push completed without interruption")
	}
	for _, mode := range []string{"last", "one"} {
		t.Run(mode, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "inbounds.json")
			c := &retirementCore{fakeAdapter: fakeAdapter{name: "amneziawg", engine: "amneziawg"}}
			s := newServerWith(t, c)
			s.cfg.InboundsStorePath = path
			applyRetirementPush(t, s, []dto.InboundDto{first, second}, 200)
			child := exec.Command(os.Args[0], "-test.run=^TestAWGWithdrawalSurvivesInterruptedPush$")
			child.Env = append(os.Environ(), "ICESLAB_TEST_AWG_INTERRUPTED_STORE="+path, "ICESLAB_TEST_AWG_INTERRUPTED_KEEP="+mode)
			output, err := child.CombinedOutput()
			var exited *exec.ExitError
			if !errors.As(err, &exited) || exited.ExitCode() != 77 {
				t.Fatalf("interruption: %v: %s", err, output)
			}
			st, err := readStored(path)
			if err != nil || !st.AWGRetirementPending || !st.AWGRetiringBindings[first.ID] {
				t.Fatal("withdrawal was not durable before dispatch", err)
			}
			bootCore := &retirementCore{fakeAdapter: fakeAdapter{name: "amneziawg", engine: "amneziawg"}}
			boot := newServerWith(t, bootCore)
			boot.cfg.InboundsStorePath = path
			boot.restoreFromStore(context.Background())
			st, err = readStored(path)
			if err != nil || st.AWGRetirementPending || len(st.AWGRetiringBindings) != 0 {
				t.Fatal("boot did not finish pending withdrawal", err)
			}
			if mode == "last" {
				if len(bootCore.applied) != 0 || len(st.Inbounds) != 0 || bootCore.idles != 1 {
					t.Fatal("boot restored withdrawn interface")
				}
			} else if !slices.Equal(bootCore.kept, []string{second.ID}) || len(bootCore.applied) != 1 || bootCore.applied[0].port != second.Port || len(st.Inbounds) != 1 || st.Inbounds[0].ID != second.ID {
				t.Fatal("boot restored the wrong binding")
			}
		})
	}
}

type startupRetirementCore struct {
	retirementCore
	started []string
}

func (c *startupRetirementCore) StartWithBindings(_ context.Context, ids []string) error {
	c.started = slices.Clone(ids)
	return nil
}

func TestAWGStartsFromWithdrawalIntentBeforeProtectedEntry(t *testing.T) {
	requireDurableRevisionFS(t)
	path := filepath.Join(t.TempDir(), "inbounds.json")
	c := &startupRetirementCore{retirementCore: retirementCore{fakeAdapter: fakeAdapter{name: "amneziawg", engine: "amneziawg"}}}
	s := newServerWith(t, c)
	s.cfg.InboundsStorePath = path
	dropped := inboundFor("amneziawg", "amneziawg")
	kept := dropped
	kept.ID = "retained"
	st := storeFile{ApplyInboundsRequest: dto.ApplyInboundsRequest{Inbounds: []dto.InboundDto{dropped, kept}, Chain: &dto.NodeChain{}}, Entry: &entryFence{Phase: "applied"}}
	if err := writeStored(path, st); err != nil {
		t.Fatal(err)
	}
	if err := s.stageAWGWithdrawals([]dto.InboundDto{kept}); err != nil {
		t.Fatal(err)
	}
	// Simulate the exact sequence from main after recording just the intent.
	ctx := context.Background()
	if err := StartStoredAdapter(ctx, c, path, s.logger); err != nil {
		t.Fatal(err)
	}
	s.restoreFromStore(ctx)
	got, err := readStored(path)
	if err != nil || !got.AWGRetirementPending || !slices.Equal(c.started, []string{kept.ID}) || c.idles != 0 || len(c.applied) != 0 {
		t.Fatal("early entry refusal altered boot selection or cleared intent", err, c.started)
	}
}

func TestProtectedEntryRefusalKeepsAWGRetirement(t *testing.T) {
	requireDurableRevisionFS(t)
	path := filepath.Join(t.TempDir(), "inbounds.json")
	c := &retirementCore{fakeAdapter: fakeAdapter{name: "amneziawg", engine: "amneziawg"}}
	s := newServerWith(t, c)
	s.cfg.InboundsStorePath = path
	st := storeFile{ApplyInboundsRequest: dto.ApplyInboundsRequest{Chain: &dto.NodeChain{}}, Entry: &entryFence{Phase: "applied"}, AWGRetirementPending: true}
	if err := writeStored(path, st); err != nil {
		t.Fatal(err)
	}
	s.restoreFromStore(context.Background())
	got, err := readStored(path)
	if err != nil || !got.AWGRetirementPending || c.idles != 0 {
		t.Fatal("refused entry acknowledged an unattempted withdrawal", err)
	}
}

func TestMissingAWGAdapterRetainsPendingDrop(t *testing.T) {
	requireDurableRevisionFS(t)
	s := newServerWith(t, core.NewAbsent("amneziawg", "amneziawg"))
	path := filepath.Join(t.TempDir(), "inbounds.json")
	s.cfg.InboundsStorePath = path
	st := storeFile{ApplyInboundsRequest: dto.ApplyInboundsRequest{Inbounds: []dto.InboundDto{inboundFor("amneziawg", "amneziawg")}}}
	if err := writeStored(path, st); err != nil {
		t.Fatal(err)
	}
	applyRetirementPush(t, s, nil, 503)
	applyRetirementPush(t, s, nil, 503)
	s.cfg.AWGAbsent = func() bool { return true }
	applyRetirementPush(t, s, nil, 200)
	got, err := readStored(path)
	if err != nil || got.AWGRetirementPending {
		t.Fatal("positive absence did not finish retirement", err)
	}
}
