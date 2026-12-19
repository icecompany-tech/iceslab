package app

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"reflect"
	"strings"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humago"
	"github.com/redis/go-redis/v9"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/access/auth"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/clientip"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/cors"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/gate"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/httpjson"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/passthrough"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/settings"
)

// ownPrefix is what this process answers itself; the old backend never sees it.
const ownPrefix = "/api/blackhole/"

// livenessPath is outside the gates and not proxied by nginx: only the container's
// health check reaches it.
const livenessPath = "/-/live"

type gateStore interface {
	Banned(ctx context.Context, ip string) (bool, error)
	Ban(ctx context.Context, ip string, ttl time.Duration) (bool, error)
	CountRequest(ctx context.Context, ip string) (gate.LimitVerdict, error)
}

type verifier interface {
	Verify(ctx context.Context, c auth.Credentials) (kernel.Principal, *kernel.Refusal)
}

type alerter interface {
	Alert(text string)
}

// Parts are what the handler is made of; a test brings its own.
type Parts struct {
	refreshSubscriptions func()
	Redis                *redis.Client
	Settings             settings.Settings
	Version              string
	Logger               *slog.Logger
	Gates                gateStore
	Alerts               alerter
	Auth                 verifier
	Client               clientip.Resolver
}

func edgeGates(p Parts) (*gate.Edge, cors.Policy, gate.ClientOf) {
	return edgeGatesWithReadiness(p, nil)
}
func edgeGatesWithReadiness(p Parts, onUnavailable func(http.ResponseWriter, *http.Request) bool) (*gate.Edge, cors.Policy, gate.ClientOf) {
	clientOf := func(r *http.Request) string {
		return p.Client.From(r.RemoteAddr, r.Header.Values("X-Forwarded-For"))
	}
	policy := cors.New(p.Settings.CORSOrigins)
	edge := gate.NewEdge(gate.EdgeOptions{
		Headers:       policy.Apply,
		OnUnavailable: onUnavailable,
		Store:         p.Gates,
		Alerts:        p.Alerts,
		Countries:     p.Settings.AdminAllowedCountries,
		BanTTL:        p.Settings.HoneypotBanTTL,
		ClientOf:      clientOf,
		Routable:      clientip.IsPublicRoutable,
		Logger:        p.Logger,
	})
	return edge, policy, clientOf
}

// NewHandler is the whole edge: liveness, gates, then own routes or the old backend.
func NewHandler(p Parts) (http.Handler, error) {
	edge, policy, clientOf := edgeGates(p)
	own := policy.Wrap(edge.Limit(ownRoutes(p)))
	legacy := passthrough.New(p.Settings.TSBackend, clientOf, p.Logger)
	// With the probe off nothing is served here yet, so the prefix is not special:
	// the old backend answers it as it answers any path it does not know.
	isOwn := func(r *http.Request) bool {
		return p.Settings.EdgeProbe && strings.HasPrefix(r.URL.Path, ownPrefix)
	}
	gated := edge.Wrap(isOwn, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Not a ServeMux at this level: it would clean and redirect paths that
		// have to reach the old backend exactly as they came.
		if isOwn(r) {
			own.ServeHTTP(w, r)
			return
		}
		legacy.ServeHTTP(w, r)
	}))
	return withLiveness(p.Version, gated), nil
}

func withLiveness(version string, gated http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == livenessPath {
			httpjson.Write(w, http.StatusOK, map[string]any{"status": "ok", "version": version})
			return
		}
		gated.ServeHTTP(w, r)
	})
}

// Spec is the API description the routes make, for the committed copy and the tests.
func Spec(p Parts) ([]byte, error) {
	mux := http.NewServeMux()
	api := humago.New(mux, apiConfig(p.Version))
	registerRoutes(api, p, true)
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

func apiConfig(version string) huma.Config {
	cfg := huma.DefaultConfig("Iceslab panel API", version)
	// The description is served by the tests and the repository for now, not by
	// the running panel.
	cfg.OpenAPIPath = ""
	cfg.DocsPath = ""
	cfg.SchemasPath = ""
	cfg.CreateHooks = nil
	// JSON as the old backend writes it, and only JSON.
	// Huma resolves structured error types such as application/problem+json by suffix.
	jsonFormat := huma.Format{Marshal: marshalJSON, Unmarshal: huma.DefaultJSONFormat.Unmarshal}
	cfg.Formats = map[string]huma.Format{"application/json": jsonFormat, "json": jsonFormat}
	cfg.DefaultFormat = "application/json"
	cfg.Components.Schemas = huma.NewMapRegistry("#/components/schemas/", schemaName)
	return cfg
}

// schemaName keeps the modules of the contexts apart: two of them may each have a
// Policy. A type of internal/<context>/<module> is named Context, Module, Type; any
// other keeps huma's name, so the committed description does not move.
func schemaName(t reflect.Type, hint string) string {
	name := huma.DefaultSchemaNamer(t, hint)
	// A pointer, slice or map has no package of its own: the type it holds has.
	for t.Kind() == reflect.Pointer || t.Kind() == reflect.Slice || t.Kind() == reflect.Array || t.Kind() == reflect.Map {
		t = t.Elem()
	}
	rest, ok := strings.CutPrefix(t.PkgPath(), "github.com/icecompany-tech/iceslab/apps/panel/internal/")
	if !ok {
		return name
	}
	parts := strings.Split(rest, "/")
	if len(parts) != 2 || parts[0] == "platform" || parts[0] == "kernel" || parts[0] == "app" {
		return name
	}
	return upperFirst(parts[0]) + upperFirst(parts[1]) + name
}

func upperFirst(s string) string {
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}

func ownRoutes(p Parts) http.Handler {
	mux := http.NewServeMux()
	api := humago.New(mux, apiConfig(p.Version))
	registerRoutes(api, p, p.Settings.EdgeProbe)
	return mux
}

// whoAmIOutput is the service route's answer.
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

// Resolve keeps the raw request: credentials and the client are read off it by the
// same functions every route uses.
func (i *whoAmIInput) Resolve(ctx huma.Context) []error {
	i.ctxRequest, _ = humago.Unwrap(ctx)
	return nil
}

func registerRoutes(api huma.API, p Parts, probe bool) {
	if !probe {
		return
	}
	// Flag ICESLAB_EDGE_PROBE, internal/platform/flags: the route the C0 gates are checked
	// through, until C1 brings the first real one.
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

// refusalError answers in the old backend's shape, {error, message}.
type refusalError struct{ r *kernel.Refusal }

func (e refusalError) Error() string             { return e.r.Error() }
func (e refusalError) GetStatus() int            { return auth.StatusOf(e.r) }
func (e refusalError) ContentType(string) string { return "application/json" }

// MarshalJSON writes the body.
func (e refusalError) MarshalJSON() ([]byte, error) {
	blob, err := httpjson.Marshal(map[string]string{"error": e.r.Code, "message": e.r.Message})
	if err != nil {
		return nil, fmt.Errorf("refusal: %w", err)
	}
	return blob, nil
}

func marshalJSON(w io.Writer, v any) error {
	blob, err := httpjson.Marshal(v)
	if err != nil {
		return fmt.Errorf("marshal: %w", err)
	}
	if _, err := w.Write(blob); err != nil {
		return fmt.Errorf("write: %w", err)
	}
	return nil
}
