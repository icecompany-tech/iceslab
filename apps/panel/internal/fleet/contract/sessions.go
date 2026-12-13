package contract

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"time"

	"github.com/google/uuid"
)

type LiveSessions struct {
	Ticket   string            `json:"ticket,omitempty"`
	Complete bool              `json:"complete"`
	Sources  []string          `json:"sources,omitempty"`
	Streams  []json.RawMessage `json:"streams,omitempty"`
	Rows     []json.RawMessage `json:"rows"`
}
type RestartSessionInput struct {
	Engine  string `json:"engine"`
	Scope   string `json:"scope"`
	Ticket  string `json:"ticket"`
	Email   string `json:"email"`
	Address string `json:"address"`
}
type RestartSessionResult struct {
	Restarted bool `json:"restarted"`
}
type SessionHTTPError struct{ Status int }

var ticketRE = regexp.MustCompile(`^[a-f0-9]{48}$`)

func (e SessionHTTPError) Error() string { return "session agent request failed" }

func (t *UserTransport) LiveSessions(ctx context.Context, nodeID uuid.UUID) (LiveSessions, error) {
	var cancel context.CancelFunc
	ctx, cancel = context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	var out LiveSessions
	resp, err := t.requestAgent(ctx, nodeID, http.MethodGet, "/sessions", nil)
	if err != nil {
		return LiveSessions{}, fmt.Errorf("read live sessions: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode/100 != 2 {
		return LiveSessions{}, SessionHTTPError{Status: resp.StatusCode}
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20+1))
	if err != nil {
		return LiveSessions{}, fmt.Errorf("read sessions response: %w", err)
	}
	if len(raw) > 8<<20 {
		return LiveSessions{}, fmt.Errorf("sessions response too large")
	}
	if err := validateLiveSessionsEnvelope(raw); err != nil {
		return LiveSessions{}, err
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return LiveSessions{}, fmt.Errorf("decode sessions response: %w", err)
	}
	return out, nil
}

func validateLiveSessionsEnvelope(raw []byte) error {
	var obj map[string]json.RawMessage
	if json.Unmarshal(raw, &obj) != nil || obj == nil {
		return fmt.Errorf("invalid sessions envelope")
	}
	complete, ok := obj["complete"]
	if !ok || string(complete) == "null" {
		return fmt.Errorf("sessions.complete is required")
	}
	var b bool
	if json.Unmarshal(complete, &b) != nil {
		return fmt.Errorf("sessions.complete must be boolean")
	}
	rows, ok := obj["rows"]
	if !ok || string(rows) == "null" {
		return fmt.Errorf("sessions.rows is required")
	}
	var r []json.RawMessage
	if json.Unmarshal(rows, &r) != nil {
		return fmt.Errorf("sessions.rows must be array")
	}
	if ticket, exists := obj["ticket"]; exists {
		if string(ticket) == "null" {
			return fmt.Errorf("sessions.ticket must be omitted or valid")
		}
		var value string
		if json.Unmarshal(ticket, &value) != nil || !ticketRE.MatchString(value) {
			return fmt.Errorf("sessions.ticket is invalid")
		}
	}
	for _, key := range []string{"sources", "streams"} {
		if v, exists := obj[key]; exists && (string(v) == "null" || json.Unmarshal(v, &r) != nil) {
			return fmt.Errorf("sessions.%s must be array", key)
		}
	}
	return nil
}

func (t *UserTransport) RestartSession(ctx context.Context, nodeID uuid.UUID, in RestartSessionInput) (RestartSessionResult, error) {
	var cancel context.CancelFunc
	ctx, cancel = context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	var out RestartSessionResult
	resp, err := t.requestAgent(ctx, nodeID, http.MethodPost, "/sessions/restart", in)
	if err != nil {
		return RestartSessionResult{}, fmt.Errorf("restart sessions: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode/100 != 2 {
		return RestartSessionResult{}, SessionHTTPError{Status: resp.StatusCode}
	}
	if err := readRestartResult(resp.Body, &out); err != nil {
		return RestartSessionResult{}, err
	}
	return out, nil
}

func readRestartResult(r io.Reader, out *RestartSessionResult) error {
	b, err := io.ReadAll(io.LimitReader(r, (1<<20)+1))
	if err != nil {
		return fmt.Errorf("read restart response: %w", err)
	}
	if len(b) > 1<<20 {
		return fmt.Errorf("restart response too large")
	}
	if err := json.Unmarshal(b, out); err != nil {
		return fmt.Errorf("decode restart response: %w", err)
	}
	return nil
}
