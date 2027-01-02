package server

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/icecompany-tech/iceslab/apps/node/internal/core"
	"github.com/icecompany-tech/iceslab/apps/node/internal/dto"
)

type restartSessionTestAdapter struct {
	fakeAdapter
	done bool
	err  error
}

func (a *restartSessionTestAdapter) LiveSessions(context.Context) (dto.LiveSessions, error) {
	return dto.LiveSessions{Rows: []dto.LiveAddress{}, Complete: true, Ticket: "ticket-1"}, nil
}

func (a *restartSessionTestAdapter) RestartSessions(context.Context, dto.RestartSessions) (bool, error) {
	return a.done, a.err
}

func postSessionRestart(t *testing.T, srv *Server) *httptest.ResponseRecorder {
	t.Helper()
	body := `{"ticket":"ticket-1","engine":"xray","scope":"all-xray-connections","email":"alice","address":"127.0.0.2"}`
	rr := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/sessions/restart", strings.NewReader(body))
	srv.routes().ServeHTTP(rr, req)
	return rr
}

func decodeSessionError(t *testing.T, rr *httptest.ResponseRecorder) dto.ErrorResponse {
	t.Helper()
	var got dto.ErrorResponse
	if err := json.NewDecoder(rr.Body).Decode(&got); err != nil {
		t.Fatalf("decode error response: %v", err)
	}
	return got
}

func TestSessionsRestartReturnsStaleSession(t *testing.T) {
	a := &restartSessionTestAdapter{fakeAdapter: fakeAdapter{name: "xray", engine: "xray"}}
	srv := newServerWith(t, a)
	rr := postSessionRestart(t, srv)

	if rr.Code != http.StatusConflict {
		t.Fatalf("status: got %d want %d; body=%s", rr.Code, http.StatusConflict, rr.Body.String())
	}
	got := decodeSessionError(t, rr)
	if got.Error != "STALE_SESSION" || got.Message != "refresh the live map" {
		t.Fatalf("error response: %+v", got)
	}
}

func TestSessionsRestartHidesAdapterError(t *testing.T) {
	a := &restartSessionTestAdapter{
		fakeAdapter: fakeAdapter{name: "xray", engine: "xray"},
		err:         errors.New("synthetic adapter internals"),
	}
	srv := newServerWith(t, a)
	rr := postSessionRestart(t, srv)

	if rr.Code != http.StatusBadGateway {
		t.Fatalf("status: got %d want %d; body=%s", rr.Code, http.StatusBadGateway, rr.Body.String())
	}
	got := decodeSessionError(t, rr)
	if got.Error != "RESTART_UNCONFIRMED" || got.Message != "Xray restart unconfirmed" {
		t.Fatalf("error response: %+v", got)
	}
	if strings.Contains(rr.Body.String(), "synthetic adapter internals") {
		t.Fatal("adapter error leaked into HTTP response")
	}
}

var _ core.CoreAdapter = (*restartSessionTestAdapter)(nil)
var _ interface {
	LiveSessions(context.Context) (dto.LiveSessions, error)
	RestartSessions(context.Context, dto.RestartSessions) (bool, error)
} = (*restartSessionTestAdapter)(nil)
