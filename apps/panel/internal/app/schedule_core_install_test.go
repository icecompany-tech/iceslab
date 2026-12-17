package app

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	fleet "github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/contract"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/coreinstall"
)

func TestExpectedCoreVersionReadsRecipeRelease(t *testing.T) {
	raw, err := json.Marshal(map[string]any{"recipe": map[string]any{"commit": "v1.2.3"}})
	if err != nil {
		t.Fatal(err)
	}
	ticket := base64.RawURLEncoding.EncodeToString(raw)
	if got := expectedCoreVersion(ticket); got != "1.2.3" {
		t.Fatalf("expected recipe version 1.2.3, got %q", got)
	}
	if got := expectedCoreVersion("not-a-ticket"); got != "" {
		t.Fatalf("malformed ticket returned version %q", got)
	}
}

func TestReconcileCoreInstallDispatchFailureIsRetryableOrAccepted(t *testing.T) {
	now := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	op := coreinstall.Operation{ID: "j", Engine: "xray", Status: coreinstall.Queued, ExpiresAt: now.Add(time.Minute)}

	retry := reconcileCoreInstall(op, coreinstall.Node{}, coreinstall.Observation{}, fmt.Errorf("%w", fleet.ErrAgentUnavailable), now)
	if retry == nil || retry.Accepted != nil || retry.Reachable == nil || *retry.Reachable || retry.Code == nil || *retry.Code != "NODE_UNREACHABLE" {
		t.Fatalf("temporary dispatch failure is not retryable: %#v", retry)
	}
	uncertain := reconcileCoreInstall(op, coreinstall.Node{}, coreinstall.Observation{}, fmt.Errorf("%w", fleet.ErrAgentUnconfirmed), now)
	if uncertain == nil || uncertain.Accepted == nil || !*uncertain.Accepted || uncertain.Status != nil {
		t.Fatalf("uncertain dispatch did not fence duplicate submit: %#v", uncertain)
	}
}

func TestReconcileCoreInstallRunningDoesNotInterruptOnOneRestart404(t *testing.T) {
	now := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	op := coreinstall.Operation{ID: "j", Engine: "xray", Status: coreinstall.Running, Accepted: true}
	first := reconcileCoreInstall(op, coreinstall.Node{}, coreinstall.Observation{Missing: true, MissingCode: "INSTALL_NOT_FOUND"}, nil, now)
	if first == nil || first.Status != nil || first.Code == nil || *first.Code != "INSTALL_STATUS_LOST" {
		t.Fatalf("one restart 404 interrupted running install: %#v", first)
	}
	op.Code = *first.Code
	second := reconcileCoreInstall(op, coreinstall.Node{}, coreinstall.Observation{Missing: true, MissingCode: "INSTALL_NOT_FOUND"}, nil, now)
	if second == nil || second.Status == nil || *second.Status != coreinstall.Interrupted {
		t.Fatalf("persistent restart 404 did not terminate lost install: %#v", second)
	}
}
