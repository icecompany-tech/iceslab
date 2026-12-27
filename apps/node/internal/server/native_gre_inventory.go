package server

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"time"

	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/node/internal/nativegre"
)

type NativeGREInventorySource func(context.Context) (nativegre.NativeGREInventory, error)

func (s *Server) handleNativeGREInventory(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if s.cfg.Payload == nil || !pinnedPanelClient(r, s.cfg.Payload.PanelClientFingerprint) {
		writeError(w, http.StatusForbidden, "PANEL_REQUIRED", "verified panel client required")
		return
	}
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", http.MethodGet)
		writeError(w, http.StatusMethodNotAllowed, "METHOD_NOT_ALLOWED", "GET only")
		return
	}
	if r.URL.RawQuery != "" || r.URL.ForceQuery {
		writeError(w, http.StatusBadRequest, "INVALID_QUERY", "query parameters are not accepted")
		return
	}
	if nativeGREInventoryHasBody(w, r) {
		writeError(w, http.StatusBadRequest, "INVALID_BODY", "request body is not accepted")
		return
	}

	nodeID, err := uuid.Parse(s.cfg.Payload.NodeID)
	source := s.cfg.NativeGRE.InventorySource()
	if source == nil {
		source = s.cfg.NativeGREInventory
	}
	if err != nil || nodeID == uuid.Nil || source == nil {
		writeNativeGREInventoryUnavailable(w)
		return
	}
	snapshot, err := source(r.Context())
	if err != nil || snapshot.Validate(nodeID, time.Now().UTC()) != nil {
		writeNativeGREInventoryUnavailable(w)
		return
	}
	snapshot.NativeGREv1 = snapshot.NativeGREv1 && s.cfg.NativeGRE.MatchesLocalEndpoint(nodeID, snapshot.Generation)

	body, err := json.Marshal(snapshot)
	if err != nil || len(body) > nativegre.NativeGREInventoryMaxBytes {
		writeNativeGREInventoryUnavailable(w)
		return
	}
	if err := s.cfg.NativeGRE.CheckInventoryOwners(r.Context(), snapshot); err != nil {
		writeNativeGREInventoryUnavailable(w)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(body)
}

func nativeGREInventoryHasBody(w http.ResponseWriter, r *http.Request) bool {
	if r.ContentLength != 0 || len(r.TransferEncoding) != 0 {
		return true
	}
	if r.Body == nil || r.Body == http.NoBody {
		return false
	}
	// HTTP/2 can expose a body reader even for an empty request. Bound the
	// read so a stream with a zero content length cannot stall the handler.
	controller := http.NewResponseController(w)
	if err := controller.SetReadDeadline(time.Now().Add(time.Second)); err != nil {
		return true
	}
	var first [1]byte
	_, err := io.ReadFull(r.Body, first[:])
	return err != io.EOF
}

func writeNativeGREInventoryUnavailable(w http.ResponseWriter) {
	writeError(w, http.StatusServiceUnavailable, "NATIVE_GRE_INVENTORY_UNAVAILABLE", "native GRE inventory unavailable")
}
