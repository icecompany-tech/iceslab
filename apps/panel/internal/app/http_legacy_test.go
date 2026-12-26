package app

// This file keeps the pre-cutover edge composition available to its historical
// tests without putting the Fastify passthrough in the production API binary.

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humago"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/access/auth"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/passthrough"
)

// newLegacyHandler is test-only: production enters through RunAPIStand and no
// longer needs the old backend URL or reverse proxy to build its handler.
func newLegacyHandler(p Parts, backend *url.URL) (http.Handler, error) {
	edge, policy, clientOf := edgeGates(p)
	own := policy.Wrap(edge.Limit(legacyOwnRoutes(p)))
	legacy := passthrough.New(backend, clientOf, p.Logger)
	isOwn := func(r *http.Request) bool {
		return p.Settings.EdgeProbe && strings.HasPrefix(r.URL.Path, ownPrefix)
	}
	gated := edge.Wrap(isOwn, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if isOwn(r) {
			own.ServeHTTP(w, r)
			return
		}
		legacy.ServeHTTP(w, r)
	}))
	return withLiveness(p.Version, gated), nil
}

func legacyOwnRoutes(p Parts) http.Handler {
	mux := http.NewServeMux()
	api := humago.New(mux, apiConfig(p.Version))
	legacyRegisterRoutes(api, p, p.Settings.EdgeProbe)
	return mux
}

// legacySpec preserves the historical route document test without shipping the
// old edge constructor in the production build.
func legacySpec(p Parts) ([]byte, error) {
	mux := http.NewServeMux()
	api := humago.New(mux, apiConfig(p.Version))
	legacyRegisterRoutes(api, p, true)
	blob, err := api.OpenAPI().MarshalJSON()
	if err != nil {
		return nil, fmt.Errorf("spec: %w", err)
	}
	var out bytes.Buffer
	if err := json.Indent(&out, blob, "", "  "); err != nil {
		return nil, fmt.Errorf("spec: %w", err)
	}
	out.WriteByte('\n')
	return out.Bytes(), nil
}

type whoAmIOutput struct {
	Body struct {
		AdminID string   `json:"adminId,omitempty" doc:"The admin the request acts for"`
		Role    string   `json:"role" doc:"The admin's role"`
		TokenID string   `json:"tokenId,omitempty" doc:"The API token, when one was used"`
		Scopes  []string `json:"scopes,omitempty" doc:"The API token's scopes"`
		Client  string   `json:"client" doc:"The address the edge takes for the client"`
	}
}

type whoAmIInput struct {
	ctxRequest *http.Request
}

func (i *whoAmIInput) Resolve(ctx huma.Context) []error {
	i.ctxRequest, _ = humago.Unwrap(ctx)
	return nil
}

func legacyRegisterRoutes(api huma.API, p Parts, probe bool) {
	if !probe {
		return
	}
	huma.Register(api, huma.Operation{
		OperationID: "edgeProbeWhoAmI",
		Method:      http.MethodGet,
		Path:        ownPrefix + "edge-probe/whoami",
		Summary:     "Who the edge takes the caller for",
		Tags:        []string{"edge"},
	}, func(ctx context.Context, in *whoAmIInput) (*whoAmIOutput, error) {
		if p.Auth == nil {
			return nil, huma.Error503ServiceUnavailable("no auth")
		}
		principal, refusal := p.Auth.Verify(ctx, auth.CredentialsOf(in.ctxRequest))
		if refusal != nil {
			return nil, refusalError{refusal}
		}
		out := &whoAmIOutput{}
		out.Body.AdminID = principal.AdminID
		out.Body.Role = principal.Role
		out.Body.Client = p.Client.From(in.ctxRequest.RemoteAddr, in.ctxRequest.Header.Values("X-Forwarded-For"))
		if principal.Token != nil {
			out.Body.TokenID = principal.Token.ID
			out.Body.Scopes = principal.Token.Scopes
		}
		return out, nil
	})
}
