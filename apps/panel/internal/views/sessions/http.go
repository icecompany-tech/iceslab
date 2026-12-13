package sessions

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"regexp"
	"unicode/utf8"

	"github.com/danielgtaylor/huma/v2"
	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/httpjson"
)

type Snapshot interface {
	List(context.Context) (any, error)
}
type Restarter interface {
	Restart(context.Context, uuid.UUID, RestartInput) (RestartResult, error)
}
type RestartInput struct {
	Engine  string `json:"engine"`
	Scope   string `json:"scope"`
	Ticket  string `json:"ticket"`
	Email   string `json:"email"`
	Address string `json:"address"`
}
type RestartResult struct {
	Restarted bool `json:"restarted"`
}
type restartHTTPInput struct {
	NodeID string `path:"nodeId"`
}
type listOutput struct{ Body any }
type restartOutput struct{ Body RestartResult }

func validRestartKey(key string) bool {
	switch key {
	case "engine", "scope", "ticket", "email", "address":
		return true
	default:
		return false
	}
}

// Zod's string max is code-point based (128 emoji are accepted), not UTF-16.
func codePointLen(s string) int { return utf8.RuneCountInString(s) }

var ticketRE = regexp.MustCompile(`^[a-f0-9]{48}$`)

func ValidTicket(s string) bool { return ticketRE.MatchString(s) }

func Register(readAPI, writeAPI huma.API, read Snapshot, restart Restarter) {
	huma.Register(readAPI, huma.Operation{OperationID: "listSessions", Method: http.MethodGet, Path: "/api/sessions"}, func(ctx context.Context, _ *struct{}) (*listOutput, error) {
		v, err := read.List(ctx)
		if err != nil {
			return nil, huma.Error500InternalServerError("Internal server error")
		}
		return &listOutput{Body: v}, nil
	})
	huma.Register(writeAPI, huma.Operation{OperationID: "restartNodeSessions", Method: http.MethodPost, Path: "/api/nodes/{nodeId}/sessions/restart"}, func(ctx context.Context, in *restartHTTPInput) (*restartOutput, error) {
		id, err := uuid.Parse(in.NodeID)
		if err != nil {
			return nil, huma.Error400BadRequest("invalid node id")
		}
		raw, ok := httpjson.ParsedJSON(ctx)
		if !ok {
			return nil, huma.Error400BadRequest("invalid restart request")
		}
		var keys map[string]json.RawMessage
		if err := json.Unmarshal(raw, &keys); err != nil {
			return nil, huma.Error400BadRequest("invalid restart request")
		}
		if len(keys) != 5 {
			return nil, huma.Error400BadRequest("invalid restart request")
		}
		for k := range keys {
			if !validRestartKey(k) {
				return nil, huma.Error400BadRequest("invalid restart request")
			}
		}
		var b RestartInput
		if err := json.Unmarshal(raw, &b); err != nil {
			return nil, huma.Error400BadRequest("invalid restart request")
		}
		if b.Engine != "xray" || b.Scope != "all-xray-connections" || !ValidTicket(b.Ticket) || codePointLen(b.Email) < 1 || codePointLen(b.Email) > 128 || net.ParseIP(b.Address) == nil {
			return nil, huma.Error400BadRequest("invalid restart request")
		}
		out, err := restart.Restart(ctx, id, b)
		if err != nil {
			return nil, restartFailure(err)
		}
		if !out.Restarted {
			return nil, restartFailure(kernel.Refuse("RESTART_UNCONFIRMED", "Restart unconfirmed"))
		}
		return &restartOutput{Body: out}, nil
	})
}

func restartFailure(err error) error {
	var refusal *kernel.Refusal
	if !errors.As(err, &refusal) {
		return fmt.Errorf("restart failed: %w", huma.Error500InternalServerError("Internal server error"))
	}
	var status int
	switch refusal.Code {
	case "NODE_NOT_FOUND":
		status = http.StatusNotFound
	case "NODE_DISABLED", "STALE_SESSION", "UPDATE_AGENT":
		status = http.StatusConflict
	case "RESTART_UNCONFIRMED":
		status = http.StatusBadGateway
	default:
		return fmt.Errorf("restart failed: %w", huma.Error500InternalServerError("Internal server error"))
	}
	return &httpjson.Answer{Status: status, Body: map[string]any{"error": refusal.Code}}
}
