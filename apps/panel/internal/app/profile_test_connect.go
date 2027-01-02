package app

import (
	"context"
	"errors"
	"net/http"

	"github.com/danielgtaylor/huma/v2"
	"github.com/google/uuid"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/httpjson"
)

// ProfileConnectResult is the public result of one binding/host probe. The
// probe itself belongs to a separate service so the HTTP contract can be
// tested without opening sockets from the panel process.
type ProfileConnectResult struct {
	BindingID          string  `json:"bindingId"`
	HostID             *string `json:"hostId"`
	HostRemark         string  `json:"hostRemark"`
	Protocol           string  `json:"protocol"`
	NodeName           string  `json:"nodeName"`
	Endpoint           string  `json:"endpoint"`
	Port               int     `json:"port"`
	Probe              string  `json:"probe"`
	Kind               string  `json:"kind"`
	SNI                *string `json:"sni,omitempty"`
	OK                 bool    `json:"ok"`
	LatencyMS          *int    `json:"latencyMs,omitempty"`
	CertCN             *string `json:"certCn,omitempty"`
	TLSVersion         *string `json:"tlsVersion,omitempty"`
	ALPN               *string `json:"alpn,omitempty"`
	HandshakeRecordMax *int    `json:"handshakeRecordMax,omitempty"`
	Error              *string `json:"error,omitempty"`
	Notes              *string `json:"notes,omitempty"`
}

// ProfileConnectTester is deliberately narrow: implementations may use the
// real panel probe service, while tests can inject a pure fake and assert that
// this route never performs network I/O itself.
type ProfileConnectTester interface {
	TestConnect(context.Context, uuid.UUID) ([]ProfileConnectResult, error)
}

// ErrProfileConnectNotFound is returned by a tester when the profile does not
// exist. The route keeps the Fastify-compatible public error and hides all
// other implementation details.
var ErrProfileConnectNotFound = errors.New("profile not found")

type profileTestConnectInput struct {
	ID string `path:"id"`
}

type profileTestConnectReply struct {
	Body struct {
		Results []ProfileConnectResult `json:"results"`
	}
}

// registerTestConnect registers POST /api/profiles/:id/test-connect. Auth and
// scoped-token checks are supplied by the operations group, just like the
// Fastify route's requireAuth + profiles:write contract.
func registerTestConnect(api huma.API, tester ProfileConnectTester) {
	huma.Register(api, huma.Operation{
		OperationID:   "testProfileConnect",
		Method:        http.MethodPost,
		Path:          "/api/profiles/{id}/test-connect",
		DefaultStatus: http.StatusOK,
		Tags:          []string{"profiles"},
	}, func(ctx context.Context, in *profileTestConnectInput) (*profileTestConnectReply, error) {
		id, refusal := httpjson.ParseUUID("id", in.ID)
		if refusal != nil {
			return nil, httpjson.Refused(http.StatusBadRequest, refusal)
		}
		if tester == nil {
			return nil, &httpjson.Answer{Status: http.StatusInternalServerError, Body: map[string]any{
				"error": "INTERNAL_ERROR", "message": "Internal server error",
			}}
		}
		results, err := tester.TestConnect(ctx, id)
		if errors.Is(err, ErrProfileConnectNotFound) {
			return nil, &httpjson.Answer{Status: http.StatusNotFound, Body: map[string]any{
				"error": "NOT_FOUND", "message": "Profile not found",
			}}
		}
		if err != nil {
			return nil, &httpjson.Answer{Status: http.StatusInternalServerError, Body: map[string]any{
				"error": "INTERNAL_ERROR", "message": "Internal server error",
			}}
		}
		if results == nil {
			results = []ProfileConnectResult{}
		}
		return &profileTestConnectReply{Body: struct {
			Results []ProfileConnectResult `json:"results"`
		}{Results: results}}, nil
	})
}
