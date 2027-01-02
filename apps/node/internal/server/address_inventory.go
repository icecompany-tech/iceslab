package server

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"net/http"
)

func (s *Server) handleAddressInventory(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if !pinnedPanelClient(r, s.cfg.Payload.PanelClientFingerprint) {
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
	snapshot, ok := s.cfg.AddressInventory.Snapshot()
	if !ok {
		writeError(w, http.StatusServiceUnavailable, "ADDRESS_INVENTORY_UNAVAILABLE", "address inventory unavailable")
		return
	}
	writeJSON(w, http.StatusOK, snapshot)
}

func pinnedPanelClient(r *http.Request, fingerprint string) bool {
	pin, err := hex.DecodeString(fingerprint)
	if err != nil || len(pin) != sha256.Size || r.TLS == nil || !r.TLS.HandshakeComplete ||
		len(r.TLS.PeerCertificates) == 0 || len(r.TLS.VerifiedChains) == 0 || len(r.TLS.VerifiedChains[0]) == 0 {
		return false
	}
	leaf := sha256.Sum256(r.TLS.PeerCertificates[0].Raw)
	verified := sha256.Sum256(r.TLS.VerifiedChains[0][0].Raw)
	return leaf == verified && subtle.ConstantTimeCompare(pin, leaf[:]) == 1
}
