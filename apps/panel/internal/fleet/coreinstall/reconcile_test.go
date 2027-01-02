package coreinstall

import (
	"fmt"
	"testing"
	"time"

	fleet "github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/contract"
)

func TestReconcileMissingTransitions(t *testing.T) {
	now := time.Date(2026, 12, 11, 0, 0, 0, 0, time.UTC)
	base := Operation{ID: "j", Engine: "hysteria", Status: Queued, ExpiresAt: now.Add(time.Minute)}
	if p := Reconcile(base, Node{}, Observation{Missing: true, MissingCode: "INSTALL_NOT_FOUND"}, false, now); p == nil || *p.Code != "" {
		t.Fatalf("unexpired non-dispatch: %#v", p)
	}
	base.Accepted = true
	if p := Reconcile(base, Node{}, Observation{Missing: true, MissingCode: "INSTALL_NOT_FOUND"}, false, now); p == nil || p.Status != nil || p.Code == nil || *p.Code != "" {
		t.Fatalf("accepted first miss: %#v", p)
	}
	base.ExpiresAt = now.Add(-time.Second)
	if p := Reconcile(base, Node{}, Observation{Missing: true, MissingCode: "INSTALL_NOT_FOUND"}, false, now); p == nil || p.Status == nil || *p.Status != Interrupted {
		t.Fatalf("accepted repeated miss: %#v", p)
	}
	base.Accepted = false
	base.ExpiresAt = now.Add(-time.Second)
	if p := Reconcile(base, Node{}, Observation{Missing: true, MissingCode: "INSTALL_NOT_FOUND"}, false, now); p == nil || *p.Code != "INSTALL_TICKET_EXPIRED" {
		t.Fatalf("expired: %#v", p)
	}
	base.ExpiresAt = now.Add(time.Minute)
	if p := Reconcile(base, Node{Disabled: true}, Observation{Missing: true, MissingCode: "INSTALL_NOT_FOUND"}, false, now); p == nil || *p.Code != "NODE_DISABLED" {
		t.Fatalf("disabled: %#v", p)
	}
}

func TestReconcileReportAndVersionGuard(t *testing.T) {
	op := Operation{ID: "j", Engine: "hysteria", Status: Running, ExpectedVersion: "v2.6.3", ExpectedToolsVersion: "v1"}
	p := Reconcile(op, Node{}, Observation{ID: "j", Engine: "hysteria", Status: Succeeded, Version: "2.6.3", ToolsVersion: "v1"}, false, time.Now())
	if p == nil || *p.Status != Succeeded || !*p.Accepted {
		t.Fatalf("success: %#v", p)
	}
	p = Reconcile(op, Node{}, Observation{ID: "j", Engine: "hysteria", Status: Succeeded, Version: "2.6.2", ToolsVersion: "v1"}, false, time.Now())
	if p == nil || *p.Status != Failed || *p.Code != "VERSION_NOT_CONFIRMED" {
		t.Fatalf("mismatch: %#v", p)
	}
	p = Reconcile(op, Node{}, Observation{ID: "other", Engine: "hysteria", Status: Succeeded}, false, time.Now())
	if p == nil || *p.Code != "INSTALL_STATUS_UNKNOWN" {
		t.Fatalf("identity: %#v", p)
	}
	p = Reconcile(Operation{ID: "j", Engine: "recipe", Status: Running, ExpectedVersion: "v1"}, Node{}, Observation{ID: "j", Engine: "recipe", Status: "future"}, false, time.Now())
	if p == nil || p.Code == nil || *p.Code != "INSTALL_STATUS_UNKNOWN" || p.Accepted != nil {
		t.Fatalf("unknown status was accepted: %#v", p)
	}
}

func TestReconcileImmediateRecipeSuccessVersionGuard(t *testing.T) {
	now := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	op := Operation{ID: "j", Engine: "recipe", Status: Queued, ExpectedVersion: "v1.2.3"}
	match := Reconcile(op, Node{}, Observation{ID: "j", Engine: "recipe", Status: Succeeded, Version: "1.2.3"}, false, now)
	if match == nil || match.Status == nil || *match.Status != Succeeded || match.Code == nil || *match.Code != "" {
		t.Fatalf("matching recipe success rejected: %#v", match)
	}
	mismatch := Reconcile(op, Node{}, Observation{ID: "j", Engine: "recipe", Status: Succeeded, Version: "9.9.9"}, false, now)
	if mismatch == nil || mismatch.Status == nil || *mismatch.Status != Failed || mismatch.Code == nil || *mismatch.Code != "VERSION_NOT_CONFIRMED" {
		t.Fatalf("mismatching recipe success accepted: %#v", mismatch)
	}
	empty := Reconcile(Operation{ID: "j", Engine: "recipe", Status: Queued}, Node{}, Observation{ID: "j", Engine: "recipe", Status: Succeeded, Version: "1.2.3"}, false, now)
	if empty == nil || empty.Status == nil || *empty.Status != Failed || empty.Code == nil || *empty.Code != "VERSION_NOT_CONFIRMED" {
		t.Fatalf("recipe success with unknown expected version accepted: %#v", empty)
	}
}

func TestReconcileUnknownFailureDoesNotTerminate(t *testing.T) {
	op := Operation{ID: "j", Engine: "hysteria", Status: Running}
	p := Reconcile(op, Node{}, Observation{Missing: true, MissingCode: "transport"}, true, time.Now())
	if p == nil || p.Status != nil || *p.Code != "NODE_UNREACHABLE" {
		t.Fatalf("unexpected: %#v", p)
	}
}

func TestReconcileTransportExpiryDoesNotClaimAcceptance(t *testing.T) {
	now := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	op := Operation{ID: "j", Engine: "xray", Status: Queued, ExpiresAt: now}
	p := Reconcile(op, Node{}, Observation{MissingCode: "transport"}, true, now)
	if p == nil || p.Status == nil || *p.Status != Failed || p.Accepted == nil || *p.Accepted || p.Reachable == nil || *p.Reachable {
		t.Fatalf("expired transport falsely confirmed installation: %#v", p)
	}
}

func TestReconcileAcceptedTransportExpiryIsNotReachable(t *testing.T) {
	now := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	op := Operation{ID: "j", Engine: "xray", Status: Queued, Accepted: true, ExpiresAt: now}
	p := Reconcile(op, Node{}, Observation{MissingCode: "transport"}, true, now)
	if p == nil || p.Status == nil || *p.Status != Interrupted || p.Accepted == nil || !*p.Accepted || p.Reachable == nil || *p.Reachable {
		t.Fatalf("expired accepted transport falsely reachable: %#v", p)
	}
}

func TestReconcileInstallerUnavailableDoesNotRemainQueued(t *testing.T) {
	now := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	op := Operation{ID: "j", Engine: "xray", Status: Queued, ExpiresAt: now.Add(time.Minute)}
	p := Reconcile(op, Node{}, Observation{Missing: true, MissingCode: "INSTALLER_UNAVAILABLE"}, true, now)
	if p == nil || p.Status == nil || *p.Status != Failed || p.Code == nil || *p.Code != "INSTALLER_UNAVAILABLE" {
		t.Fatalf("installer unavailable remained queued: %#v", p)
	}
}

func TestReconcileRunningSurvivesOneMissingStatusButNotARepeatedOne(t *testing.T) {
	now := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	op := Operation{ID: "j", Engine: "xray", Status: Running, Accepted: true}
	first := Reconcile(op, Node{}, Observation{Missing: true, MissingCode: "INSTALL_NOT_FOUND"}, true, now)
	if first == nil || first.Status != nil || first.Code == nil || *first.Code != "INSTALL_STATUS_LOST" {
		t.Fatalf("single missing status interrupted running install: %#v", first)
	}
	op.Code = *first.Code
	second := Reconcile(op, Node{}, Observation{Missing: true, MissingCode: "INSTALL_NOT_FOUND"}, true, now)
	if second == nil || second.Status == nil || *second.Status != Interrupted || second.Accepted == nil || !*second.Accepted {
		t.Fatalf("repeated missing status did not terminate lost running install: %#v", second)
	}
}

func TestDispatchFailureDistinguishesRetryFromUncertainSubmit(t *testing.T) {
	now := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	op := Operation{ID: "j", Engine: "xray", Status: Queued, ExpiresAt: now.Add(time.Minute)}
	retry := DispatchFailure(op, fmt.Errorf("read target: %w", fleet.ErrAgentUnavailable), now)
	if retry == nil || retry.Accepted != nil || retry.Reachable == nil || *retry.Reachable || retry.Code == nil || *retry.Code != "NODE_UNREACHABLE" {
		t.Fatalf("unavailable submit was not retryable: %#v", retry)
	}
	uncertain := DispatchFailure(op, fmt.Errorf("submit core installation: %w", fleet.ErrAgentUnconfirmed), now)
	if uncertain == nil || uncertain.Accepted == nil || !*uncertain.Accepted || uncertain.Status != nil || uncertain.Code == nil || *uncertain.Code != "INSTALL_UNCONFIRMED" {
		t.Fatalf("uncertain submit allowed duplicate dispatch: %#v", uncertain)
	}
}
