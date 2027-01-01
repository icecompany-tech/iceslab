//go:build linux

package xray

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

func TestSockoptPublicationRetry(t *testing.T) {
	a := sockoptAdapter(t)
	originalPath := a.cfg.ConfigPath
	withLegacyKey := func(raw []byte) []byte {
		return bytes.Replace(raw, []byte(`}`), []byte(`,"realityPrivateKey":"fake-private-key-for-testing"}`), 1)
	}
	legacyWire := bytes.Replace(withLegacyKey(sockoptWire("")), []byte(`"inboundId":"dddddddd-4444-4000-8000-000000000004",`), nil, 1)
	if err := a.ApplyInbound(8443, legacyWire); err != nil {
		t.Fatal("cannot publish the legacy inbound")
	}
	initial, err := os.ReadFile(originalPath)
	if err != nil {
		t.Fatal("cannot save the initial Xray config")
	}

	blocker := filepath.Join(t.TempDir(), "not-a-directory")
	if err := os.WriteFile(blocker, []byte("fixture"), 0o600); err != nil {
		t.Fatal("cannot create the path blocker")
	}
	blockedPath := filepath.Join(blocker, "config.json")
	newLegacy := bytes.Replace(withLegacyKey(sockoptWire(`,"tcpUserTimeout":3000`)), []byte(`"inboundId":"dddddddd-4444-4000-8000-000000000004",`), nil, 1)
	a.cfg.ConfigPath = blockedPath
	if err := a.ApplyInbound(8443, newLegacy); err == nil {
		t.Fatal("legacy publication unexpectedly succeeded through a file parent")
	}
	if got, readErr := os.ReadFile(originalPath); readErr != nil || !bytes.Equal(got, initial) {
		t.Fatal("failed legacy publication changed the original config")
	}
	if err := a.ApplyInbound(8443, newLegacy); err == nil {
		t.Fatal("repeated legacy publication unexpectedly succeeded through a file parent")
	}
	if got, readErr := os.ReadFile(originalPath); readErr != nil || !bytes.Equal(got, initial) {
		t.Fatal("repeated failed legacy publication changed the original config")
	}

	a.cfg.ConfigPath = originalPath
	if err := a.ApplyInbound(8443, newLegacy); err != nil {
		t.Fatal("legacy publication did not recover after restoring the path")
	}
	published, legacySockopt := readXraySockoptConfig(t, originalPath, 8443)
	if legacySockopt["tcpUserTimeout"] != 3000 || bytes.Equal(published, initial) {
		t.Fatal("recovered legacy publication did not publish the new timeout")
	}
	stableLegacy := append([]byte(nil), published...)
	stableLegacyInfo, err := os.Stat(originalPath)
	if err != nil {
		t.Fatal("cannot stat the published legacy config")
	}
	if err := a.ApplyInbound(8443, newLegacy); err != nil {
		t.Fatal("identical legacy publication was not idempotent")
	}
	afterLegacyInfo, err := os.Stat(originalPath)
	if err != nil {
		t.Fatal("cannot stat the repeated legacy config")
	}
	if got, readErr := os.ReadFile(originalPath); readErr != nil || !bytes.Equal(got, stableLegacy) ||
		!os.SameFile(stableLegacyInfo, afterLegacyInfo) || !stableLegacyInfo.ModTime().Equal(afterLegacyInfo.ModTime()) {
		t.Fatal("identical legacy publication rewrote the config")
	}

	const identifiedID = "dddddddd-4444-4000-8000-000000000004"
	identifiedWire := sockoptWire("")
	if err := a.ApplyIdentifiedInbound(identifiedID, 8444, identifiedWire); err != nil {
		t.Fatal("cannot publish the identified inbound")
	}
	identifiedInitial, err := os.ReadFile(originalPath)
	if err != nil {
		t.Fatal("cannot save the identified config")
	}
	newIdentified := sockoptWire(`,"tcpUserTimeout":4000`)
	a.cfg.ConfigPath = blockedPath
	if err := a.ApplyIdentifiedInbound(identifiedID, 8444, newIdentified); err == nil {
		t.Fatal("identified publication unexpectedly succeeded through a file parent")
	}
	if err := a.ApplyIdentifiedInbound(identifiedID, 8444, newIdentified); err == nil {
		t.Fatal("repeated identified publication unexpectedly succeeded through a file parent")
	}
	if got, readErr := os.ReadFile(originalPath); readErr != nil || !bytes.Equal(got, identifiedInitial) {
		t.Fatal("failed identified publication changed the original config")
	}

	a.cfg.ConfigPath = originalPath
	if err := a.ApplyIdentifiedInbound(identifiedID, 8444, newIdentified); err != nil {
		t.Fatal("identified publication did not recover after restoring the path")
	}
	identifiedPublished, identifiedSockopt := readXraySockoptConfig(t, originalPath, 8444)
	if identifiedSockopt["tcpUserTimeout"] != 4000 || bytes.Equal(identifiedPublished, identifiedInitial) {
		t.Fatal("recovered identified publication did not publish the new timeout")
	}
	identifiedPublishedInfo, err := os.Stat(originalPath)
	if err != nil {
		t.Fatal("cannot stat the published identified config")
	}
	if err := a.ApplyIdentifiedInbound(identifiedID, 8444, newIdentified); err != nil {
		t.Fatal("identical identified publication was not idempotent")
	}
	afterIdentifiedInfo, err := os.Stat(originalPath)
	if err != nil {
		t.Fatal("cannot stat the repeated identified config")
	}
	if got, readErr := os.ReadFile(originalPath); readErr != nil || !bytes.Equal(got, identifiedPublished) ||
		!os.SameFile(identifiedPublishedInfo, afterIdentifiedInfo) || !identifiedPublishedInfo.ModTime().Equal(afterIdentifiedInfo.ModTime()) {
		t.Fatal("identical identified publication rewrote the config")
	}
}
