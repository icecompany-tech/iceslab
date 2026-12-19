package xray

import (
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"testing"
)

// The server calls ApplyCascade before the per-inbound applies, then calls
// RetainInbounds even when the full ApplyInbounds request is empty. Removing
// the last inbound must therefore remove a node-level cascade as well.
func TestEmptyApplyInboundsRemovesLastNodeCascade(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.json")
	a := New(Config{ConfigPath: path, Inbound: validInbound()}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err := a.ApplyCascade(cascadeFragmentsFixture(t)); err != nil {
		t.Fatalf("ApplyCascade: %v", err)
	}
	if err := a.ApplyInbound(443, cascadeEntryInboundWire(t, nil)); err != nil {
		t.Fatalf("ApplyInbound: %v", err)
	}
	if blob, err := os.ReadFile(path); err != nil {
		t.Fatalf("read initial config: %v", err)
	} else if !containsTag(t, blob, "cascade-link-out-d1-0") {
		t.Fatal("fixture: the cascade was not present before the empty ApplyInbounds")
	}

	// Empty ApplyInbounds: no ApplyInbound follows the node-level nil block.
	if err := a.ApplyCascade(nil); err != nil {
		t.Fatalf("ApplyCascade(nil): %v", err)
	}
	if err := a.RetainInbounds(nil); err != nil {
		t.Fatalf("RetainInbounds(nil): %v", err)
	}

	blob, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read written config: %v", err)
	}
	if containsTag(t, blob, "cascade-link-out-d1-0") {
		t.Fatal("the last node-level cascade survived an empty ApplyInbounds")
	}
}

// An explicit node-level cascade is still current until the next node-level
// block says otherwise. RetainInbounds(nil) must not erase that active drawing
// merely because there are no ordinary bindings yet.
func TestRetainEmptyKeepsCurrentNodeCascade(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.json")
	a := New(Config{ConfigPath: path, Inbound: validInbound()}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err := a.ApplyCascade(cascadeFragmentsFixture(t)); err != nil {
		t.Fatalf("ApplyCascade: %v", err)
	}
	if err := a.RetainInbounds(nil); err != nil {
		t.Fatalf("RetainInbounds(nil): %v", err)
	}

	blob, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read written config: %v", err)
	}
	if !containsTag(t, blob, "cascade-link-out-d1-0") {
		t.Fatal("an explicit current node-level cascade was erased by empty RetainInbounds")
	}
}
