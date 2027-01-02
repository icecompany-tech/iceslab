package app

import (
	"encoding/base64"
	"fmt"
	"strings"
	"testing"
	"time"

	fleet "github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/contract"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/coreinstall"
)

func TestCoreInstallVersionsFromTicket(t *testing.T) {
	const commit = "0123456789abcdef0123456789abcdef01234567"
	for _, tc := range []struct{ name, engine, body, version string }{
		{"tproxy", "tproxy-server", `{"engine":"tproxy-server","recipe":{"engine":"tproxy-server","commit":"` + commit + `"}}`, commit},
		{"naive", "naive", `{"engine":"naive","recipe":{"engine":"naive","caddy":"v2.8.4","xcaddy":"v0.4.4","forwardproxy":"v0.0.0-20261211010203-0123456789ab"}}`, "2.8.4"},
		{"mieru", "mieru", `{"engine":"mieru","coreVersions":{"mita":{"version":"v3.0.0"}}}`, "3.0.0"},
		{"mtproto", "mtproto", `{"engine":"mtproto","coreVersions":{"mtg":{"version":"v2.2.0"}}}`, "2.2.0"},
		{"legacy-mieru", "mieru", `{"engine":"mieru","coreVersions":{"mieru":{"version":"v3.0.0"}}}`, "3.0.0"},
		{"foreign-component", "mtproto", `{"engine":"mtproto","coreVersions":{"mita":{"version":"v2.2.0"}}}`, ""},
		{"ambiguous-components", "mtproto", `{"engine":"mtproto","coreVersions":{"mtg":{"version":"v2.2.0"},"mita":{"version":"v2.2.0"}}}`, ""},
		{"wrong-engine", "xray", `{"engine":"hysteria","coreVersions":{"xray":{"version":"v2.2.0"}}}`, ""},
		{"malformed-ticket", "xray", "not JSON", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ticket := base64.RawURLEncoding.EncodeToString([]byte(tc.body))
			op := coreInstallOperation(coreinstall.Operation{Engine: tc.engine}, ticket)
			if op.ExpectedVersion != tc.version || op.ExpectedToolsVersion != "" {
				t.Fatal("wrong versions from ticket")
			}
		})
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

func TestCoreInstallAWGReceiptVersions(t *testing.T) {
	const recipe = `"recipe":{"engine":"amneziawg","moduleTag":"v3.1.9","moduleCommit":"0123456789abcdef0123456789abcdef01234567","toolsTag":"v3.1.7","toolsCommit":"0123456789abcdef0123456789abcdef01234567"}`
	now := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name, raw, engine, tools, status, code string
	}{
		{"matching", recipe, "amneziawg", "3.1.7", coreinstall.Succeeded, ""},
		{"empty-tools-ack", recipe, "amneziawg", "", coreinstall.Failed, "VERSION_NOT_CONFIRMED"},
		{"wrong-tools-ack", recipe, "amneziawg", "3.1.8", coreinstall.Failed, "VERSION_NOT_CONFIRMED"},
		{"wrong-engine-ack", recipe, "xray", "3.1.7", "", "INSTALL_STATUS_UNKNOWN"},
		{"missing-tools-tag", strings.Replace(recipe, `,"toolsTag":"v3.1.7"`, "", 1), "amneziawg", "3.1.7", coreinstall.Failed, "VERSION_NOT_CONFIRMED"},
		{"wrong-recipe-engine", strings.Replace(recipe, `"engine":"amneziawg"`, `"engine":"naive"`, 1), "amneziawg", "3.1.7", coreinstall.Failed, "VERSION_NOT_CONFIRMED"},
		{"mixed-awg-generations", strings.Replace(recipe, `"toolsTag":"v3.1.7"`, `"toolsTag":"v1.0.7"`, 1), "amneziawg", "1.0.7", coreinstall.Failed, "VERSION_NOT_CONFIRMED"},
	} {
		for _, status := range []string{coreinstall.Queued, coreinstall.Running} {
			t.Run(tc.name+"/"+status, func(t *testing.T) {
				ticket := base64.RawURLEncoding.EncodeToString([]byte(`{"engine":"amneziawg",` + tc.raw + `}`))
				op := coreInstallOperation(coreinstall.Operation{
					ID: "j", Engine: "amneziawg", Status: status, Accepted: status == coreinstall.Running, ExpiresAt: now.Add(time.Minute),
				}, ticket)
				obs := coreinstall.Observation{ID: op.ID, Engine: tc.engine, Status: coreinstall.Succeeded, Version: "3.1.9", ToolsVersion: tc.tools}
				patch := reconcileCoreInstall(op, coreinstall.Node{}, obs, nil, now)
				if patch == nil || patch.Code == nil || *patch.Code != tc.code ||
					(tc.status == "" && patch.Status != nil) || (tc.status != "" && (patch.Status == nil || *patch.Status != tc.status)) {
					t.Fatalf("unexpected acknowledgement result for %s", tc.name)
				}
			})
		}
	}
}
