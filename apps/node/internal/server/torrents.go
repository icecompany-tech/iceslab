package server

import (
	"github.com/icecompany-tech/iceslab/apps/node/internal/dto"
	"net/http"
)

func (s *Server) handleTorrentObservations(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, 405, "METHOD_NOT_ALLOWED", "POST only")
		return
	}
	var body struct {
		Recording *bool `json:"recording"`
	}
	if decodeJSONBody(w, r, &body) != nil {
		return
	}
	if body.Recording == nil {
		writeError(w, 400, "INVALID", "recording is required")
		return
	}
	for _, adapter := range s.cfg.Adapters {
		if source, ok := adapter.(interface {
			TorrentObservations(bool) dto.TorrentObservation
		}); ok {
			writeJSON(w, 200, source.TorrentObservations(*body.Recording))
			return
		}
	}
	writeJSON(w, 200, dto.TorrentObservation{Samples: []dto.TorrentSample{}})
}
