package coreinstall

import (
	"testing"
	"time"
)

func TestReconcileMissingTransitions(t *testing.T) {
	now := time.Date(2026, 12, 11, 0, 0, 0, 0, time.UTC)
	base := Operation{ID:"j", Engine:"hysteria", Status:Queued, ExpiresAt:now.Add(time.Minute)}
	if p := Reconcile(base, Node{}, Observation{Missing:true, MissingCode:"INSTALL_NOT_FOUND"}, false, now); p == nil || *p.Code != "" { t.Fatalf("unexpired non-dispatch: %#v", p) }
	base.Accepted = true
	if p := Reconcile(base, Node{}, Observation{Missing:true, MissingCode:"INSTALL_NOT_FOUND"}, false, now); p == nil || *p.Status != Interrupted { t.Fatalf("accepted: %#v", p) }
	base.Accepted = false; base.ExpiresAt = now.Add(-time.Second)
	if p := Reconcile(base, Node{}, Observation{Missing:true, MissingCode:"INSTALL_NOT_FOUND"}, false, now); p == nil || *p.Code != "INSTALL_TICKET_EXPIRED" { t.Fatalf("expired: %#v", p) }
	base.ExpiresAt = now.Add(time.Minute)
	if p := Reconcile(base, Node{Disabled:true}, Observation{Missing:true, MissingCode:"INSTALL_NOT_FOUND"}, false, now); p == nil || *p.Code != "NODE_DISABLED" { t.Fatalf("disabled: %#v", p) }
}

func TestReconcileReportAndVersionGuard(t *testing.T) {
	op := Operation{ID:"j", Engine:"hysteria", Status:Running, ExpectedVersion:"v2.6.3", ExpectedToolsVersion:"v1"}
	p := Reconcile(op, Node{}, Observation{ID:"j", Engine:"hysteria", Status:Succeeded, Version:"2.6.3", ToolsVersion:"v1"}, false, time.Now())
	if p == nil || *p.Status != Succeeded || !*p.Accepted { t.Fatalf("success: %#v", p) }
	p = Reconcile(op, Node{}, Observation{ID:"j", Engine:"hysteria", Status:Succeeded, Version:"2.6.2", ToolsVersion:"v1"}, false, time.Now())
	if p == nil || *p.Status != Failed || *p.Code != "VERSION_NOT_CONFIRMED" { t.Fatalf("mismatch: %#v", p) }
	p = Reconcile(op, Node{}, Observation{ID:"other", Engine:"hysteria", Status:Succeeded}, false, time.Now())
	if p == nil || *p.Code != "INSTALL_STATUS_UNKNOWN" { t.Fatalf("identity: %#v", p) }
}

func TestReconcileUnknownFailureDoesNotTerminate(t *testing.T) {
	op := Operation{ID:"j", Engine:"hysteria", Status:Running}
	p := Reconcile(op, Node{}, Observation{Missing:true, MissingCode:"transport"}, true, time.Now())
	if p == nil || p.Status != nil || *p.Code != "INSTALLER_UNAVAILABLE" { t.Fatalf("unexpected: %#v", p) }
}
