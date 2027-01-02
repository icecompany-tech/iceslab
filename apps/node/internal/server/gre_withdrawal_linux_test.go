package server

import (
	"bytes"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/node/internal/dto"
	"github.com/icecompany-tech/iceslab/apps/node/internal/payload"
)

func TestGREWithdrawalReceiptAllowsLegacyApplyAfterRestart(t *testing.T) {
	for _, tc := range []struct {
		name     string
		revision int
		removed  bool
		want     int
	}{
		{"pending cleanup", 8, false, http.StatusConflict},
		{"stale cleanup", 7, true, http.StatusConflict},
		{"confirmed cleanup", 8, true, http.StatusOK},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stateDir := t.TempDir()
			if err := os.Chmod(stateDir, 0o700); err != nil {
				t.Fatal(err)
			}
			body, err := os.ReadFile("testdata/gre-panel-entry.json")
			if err != nil {
				t.Fatal(err)
			}
			var saved dto.ApplyInboundsRequest
			if err := json.Unmarshal(body, &saved); err != nil || saved.Chain == nil || len(saved.Chain.GRETunnels) != 1 {
				t.Fatal("bad GRE fixture")
			}
			store := filepath.Join(stateDir, "inbounds.json")
			if err := writePushStore(store, saved); err != nil {
				t.Fatal(err)
			}
			leg := saved.Chain.GRETunnels[0]
			receipt := map[string]any{"Slot": 3, "Owner": uuid.New(), "LinkID": leg.LinkID, "Revision": tc.revision, "Removed": tc.removed,
				"Policy": map[string]string{"Local": "172.23.197.1", "Peer": leg.RemoteInner}}
			if err := os.WriteFile(filepath.Join(stateDir, "gre-l3.json"), greSmokeJSON(t, receipt), 0o600); err != nil {
				t.Fatal(err)
			}
			restarted, err := New(Config{Logger: slog.New(slog.NewTextHandler(io.Discard, nil)), Payload: &payload.Payload{}, InboundsStorePath: store})
			if err != nil {
				t.Fatal(err)
			}
			restarted.greRetired = func(legs []dto.ChainGRETunnel) bool { return durableGREWithdrawal(stateDir, legs) }
			w := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodPost, "/applyInbounds", bytes.NewBufferString(`{"inbounds":[]}`))
			restarted.handleApplyInbounds(w, req)
			if w.Code != tc.want {
				t.Fatalf("legacy apply after restart status=%d want=%d", w.Code, tc.want)
			}
		})
	}
}
