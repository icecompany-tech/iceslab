package app

import (
	"context"
	"net/http"
	"strings"

	"github.com/google/uuid"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/httpjson"
)

// heartbeatStatusReader is the narrow panel-side dependency for the agent
// heartbeat endpoint. Registration and the database-backed implementation are
// intentionally supplied by the caller.
type heartbeatStatusReader interface {
	HeartbeatStatus(context.Context, string) (uuid.UUID, string, error)
}

type heartbeatHTTP struct {
	reader  heartbeatStatusReader
	observe func(context.Context, uuid.UUID, string)
}

func newHeartbeatHTTP(reader heartbeatStatusReader) http.Handler {
	return heartbeatHTTP{reader: reader}
}

func (h heartbeatHTTP) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	auth := r.Header.Get("Authorization")
	if auth == "" || !strings.HasPrefix(auth, "Bearer ") {
		httpjson.Write(w, http.StatusUnauthorized, map[string]string{"error": "MISSING_BEARER"})
		return
	}
	token := strings.TrimSpace(strings.TrimPrefix(auth, "Bearer "))
	if h.reader == nil {
		httpjson.Write(w, http.StatusInternalServerError, map[string]string{"error": "INTERNAL_ERROR", "message": "Internal server error"})
		return
	}
	id, status, err := h.reader.HeartbeatStatus(r.Context(), token)
	if err != nil {
		httpjson.Write(w, http.StatusInternalServerError, map[string]string{"error": "INTERNAL_ERROR", "message": "Internal server error"})
		return
	}
	switch status {
	case "active", "disabled":
		if start := strings.TrimSpace(r.Header.Get("X-Agent-Start-Time")); h.observe != nil && start != "" {
			h.observe(r.Context(), id, start)
		}
		httpjson.Write(w, http.StatusOK, map[string]string{"status": status})
	case "gone":
		httpjson.Write(w, http.StatusGone, map[string]string{"error": "GONE"})
	case "invalid":
		httpjson.Write(w, http.StatusUnauthorized, map[string]string{"error": "INVALID_TOKEN"})
	default:
		httpjson.Write(w, http.StatusInternalServerError, map[string]string{"error": "INTERNAL_ERROR", "message": "Internal server error"})
	}
}
