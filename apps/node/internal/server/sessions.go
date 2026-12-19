package server

import (
	"context"
	"github.com/icecompany-tech/iceslab/apps/node/internal/dto"
	"net/http"
)

type liveSessionCore interface {
	LiveSessions(context.Context) (dto.LiveSessions, error)
	RestartSessions(context.Context, dto.RestartSessions) (bool, error)
}

func (s *Server) handleSessions(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	restart := r.URL.Path == "/sessions/restart"
	if (!restart && r.Method != http.MethodGet) || (restart && r.Method != http.MethodPost) {
		writeError(w, 405, "METHOD_NOT_ALLOWED", "wrong method")
		return
	}
	if !restart {
		s.readSessionSources(w, r)
		return
	}
	for _, adapter := range s.cfg.Adapters {
		source, ok := adapter.(liveSessionCore)
		if !ok {
			continue
		}
		var body dto.RestartSessions
		if decodeJSONBody(w, r, &body) != nil {
			return
		}
		s.pushMu.Lock()
		done, err := source.RestartSessions(r.Context(), body)
		s.pushMu.Unlock()
		if err != nil {
			writeError(w, 502, "RESTART_UNCONFIRMED", "Xray restart unconfirmed")
			return
		}
		if !done {
			writeError(w, 409, "STALE_SESSION", "refresh the live map")
			return
		}
		writeJSON(w, 200, map[string]bool{"restarted": true})
		return
	}
	writeError(w, 409, "UNSUPPORTED_CORE", "no live Xray session source")
}

func (s *Server) readSessionSources(w http.ResponseWriter, r *http.Request) {
	summary := dto.LiveSessions{Rows: []dto.LiveAddress{}, Complete: true}
	for _, adapter := range s.cfg.Adapters {
		if source, ok := adapter.(liveSessionCore); ok {
			if configured, ok := adapter.(interface{ SessionSourceConfigured() bool }); ok && !configured.SessionSourceConfigured() {
				continue
			}
			snap, err := source.LiveSessions(r.Context())
			if err != nil {
				summary.Complete = false
				continue
			}
			summary.Rows, summary.Ticket = snap.Rows, snap.Ticket
			summary.Complete = summary.Complete && snap.Complete
			summary.Sources = append(summary.Sources, "xray")
		}
		if source, ok := adapter.(interface {
			LiveStreams(context.Context) ([]dto.LiveStream, bool, error)
		}); ok {
			rows, configured, err := source.LiveStreams(r.Context())
			if !configured {
				continue
			}
			if err != nil {
				summary.Complete = false
				continue
			}
			summary.Streams = append(summary.Streams, rows...)
			summary.Sources = append(summary.Sources, "hysteria")
		}
	}
	if len(summary.Sources) == 0 {
		writeError(w, 503, "CORE_UNAVAILABLE", "no live session source")
		return
	}
	writeJSON(w, 200, summary)
}
