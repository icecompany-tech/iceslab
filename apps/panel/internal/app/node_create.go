package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/danielgtaylor/huma/v2"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/nodecreate"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/nodeinput"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/nodematerial"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/nodeticket"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/httpjson"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/views/nodes"
)

type nodeMaterials struct {
	version, email string
	clock          kernel.Clock
}
type panelIPContextKey struct{}

func installInput(r nodecreate.MaterialRequest) (nodematerial.Input, error) {
	in := nodematerial.Input{NodeID: r.NodeID, Name: r.Name, Address: r.Address, PanelURL: r.PanelURL, HeartbeatSecret: r.HeartbeatSecret}
	if len(r.CoreRecipes) > 0 {
		if err := json.Unmarshal(r.CoreRecipes, &in.CoreRecipes); err != nil {
			return in, errors.New("invalid stored installation recipes")
		}
	}
	if len(r.CoreVersions) > 0 {
		if err := json.Unmarshal(r.CoreVersions, &in.CoreVersions); err != nil {
			return in, errors.New("invalid resolved installation versions")
		}
	}
	return in, nil
}

func (s nodeMaterials) Issue(ctx context.Context, tx pgx.Tx, r nodecreate.MaterialRequest) (nodecreate.Materials, error) {
	var out nodecreate.Materials
	in, err := installInput(r)
	if err != nil {
		return out, err
	}
	m, err := nodematerial.Issue(ctx, tx, in)
	if err != nil {
		return out, fmt.Errorf("issue node identity: %w", err)
	}
	var ticket nodeticket.Ticket
	if strings.HasPrefix(strings.ToLower(strings.TrimSpace(r.PanelURL)), "http://") {
		ticket, err = nodeticket.IssueFile(ctx, tx, nodeticket.FileSettings{NodeID: r.NodeID, Name: r.Name, Address: r.Address, IntendedEngines: r.IntendedEngines, Hardening: r.Hardening, CoreVersions: r.CoreVersions, CoreRecipes: r.CoreRecipes, HeartbeatSecret: r.HeartbeatSecret}, s.clock)
	} else {
		ticket, err = nodeticket.Issue(ctx, tx, r.NodeID, s.clock)
	}
	if err != nil {
		return out, fmt.Errorf("issue install ticket: %w", err)
	}
	var h nodeticket.Hardening
	if len(r.Hardening) > 0 {
		if err := json.Unmarshal(r.Hardening, &h); err != nil {
			return out, errors.New("invalid stored installation hardening")
		}
	}
	_, web := in.CoreRecipes["tproxy-server"]
	ip, _ := ctx.Value(panelIPContextKey{}).(string)
	cmd, file, err := nodeticket.Command(nodeticket.Install{PanelURL: r.PanelURL, Token: ticket.Token, Address: r.Address, PanelIP: ip, ACMEEmail: s.email, PanelVersion: s.version, Engines: r.IntendedEngines, IncludeWeb: web, Hardening: h})
	if err != nil {
		return out, fmt.Errorf("render install command: %w", err)
	}
	return nodecreate.Materials{CABootstrapped: m.CABootstrapped, Payload: m.Payload, Bootstrap: nodecreate.Bootstrap{Token: ticket.Token, ExpiresAt: ticket.ExpiresAt, Command: cmd, PayloadOnly: file}}, nil
}

func (w *operatorWriters) EnqueueNodeCreated(ctx context.Context, tx pgx.Tx, id uuid.UUID, name string) error {
	if err := w.nodes.EnqueueInboundSync(ctx, tx, id); err != nil {
		return fmt.Errorf("schedule initial inbound sync: %w", err)
	}
	if err := w.notifications.EnqueueNodeCreated(ctx, tx, id, name); err != nil {
		return fmt.Errorf("schedule node notification: %w", err)
	}
	return nil
}

type nodeCreateWriter interface {
	Create(context.Context, nodeinput.Create, string) (nodecreate.Result, error)
}
type installTicketReply struct {
	Token       string `json:"token"`
	ExpiresAt   string `json:"expiresAt"`
	Command     string `json:"command"`
	PayloadOnly bool   `json:"payloadOnly"`
}
type createNodeReply struct {
	CacheControl string `header:"Cache-Control"`
	Body         struct {
		nodes.PublicNode
		Payload   string             `json:"payload"`
		Bootstrap installTicketReply `json:"bootstrap"`
	}
}

type bootstrapReply struct {
	Token                    string `json:"token"`
	ExpiresAt                string `json:"expiresAt"`
	Command                  string `json:"command"`
	PayloadOnly              bool   `json:"payloadOnly"`
	PayloadDownloadAvailable bool   `json:"payloadDownloadAvailable,omitempty"`
}

func registerNodeBootstrap(api huma.API, pool *pgxpool.Pool, materials nodeMaterials, origin string) {
	type pathInput struct {
		ID string `path:"id"`
	}
	makeReply := func(ctx context.Context, id uuid.UUID) (*bootstrapReply, error) {
		if origin == "" {
			return nil, createAnswer(503, "BOOTSTRAP_UNAVAILABLE", "Bootstrap unavailable")
		}
		var req nodecreate.MaterialRequest
		var mat nodecreate.Materials
		err := pgx.BeginTxFunc(ctx, pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
			var err error
			req, err = nodecreate.RedeemMaterial(ctx, tx, id, origin)
			if err != nil {
				return fmt.Errorf("read node bootstrap material: %w", err)
			}
			mat, err = materials.Issue(ctx, tx, req)
			if err != nil {
				return err
			}
			return nil
		})
		if err != nil {
			return nil, createRefusal(err)
		}
		out := &bootstrapReply{Token: mat.Bootstrap.Token, ExpiresAt: httpjson.ISO(mat.Bootstrap.ExpiresAt), Command: mat.Bootstrap.Command, PayloadOnly: mat.Bootstrap.PayloadOnly}
		if mat.Bootstrap.PayloadOnly {
			if p, ok := kernel.ActingPrincipal(ctx); ok && p.Token == nil {
				out.PayloadDownloadAvailable = true
			}
		}
		return out, nil
	}
	huma.Register(api, huma.Operation{OperationID: "bootstrapNode", Method: http.MethodPost, Path: "/api/nodes/{id}/bootstrap", DefaultStatus: http.StatusCreated, Tags: []string{"nodes"}}, func(ctx context.Context, in *pathInput) (*bootstrapReply, error) {
		id, refusal := httpjson.ParseUUID("id", in.ID)
		if refusal != nil {
			return nil, httpjson.Refused(400, refusal)
		}
		return makeReply(ctx, id)
	})
	huma.Register(api, huma.Operation{OperationID: "downloadNodeBootstrapPayload", Method: http.MethodPost, Path: "/api/nodes/{id}/bootstrap/payload", Tags: []string{"nodes"}}, func(ctx context.Context, in *pathInput) (*struct {
		Body string `contentType:"text/plain"`
	}, error) {
		if p, ok := kernel.ActingPrincipal(ctx); ok && p.Token != nil {
			return nil, createAnswer(403, "FORBIDDEN", "Sign in to the panel to download an installation file.")
		}
		id, refusal := httpjson.ParseUUID("id", in.ID)
		if refusal != nil {
			return nil, httpjson.Refused(400, refusal)
		}
		raw, ok := httpjson.ParsedJSON(ctx)
		if !ok {
			return nil, httpjson.Refused(400, kernel.Refuse("VALIDATION_ERROR", "request body is required"))
		}
		var body struct {
			Token string `json:"token"`
		}
		if err := json.Unmarshal(raw, &body); err != nil || body.Token == "" {
			return nil, httpjson.Refused(400, kernel.Refuse("VALIDATION_ERROR", "token is required"))
		}
		payload, err := redeemNodeForID(ctx, pool, origin, body.Token, id)
		if err != nil {
			status, code, msg := bootstrapRefusal(err)
			return nil, &httpjson.Answer{Status: status, Body: map[string]any{"error": code, "message": msg}}
		}
		return &struct {
			Body string `contentType:"text/plain"`
		}{Body: payload}, nil
	})
}

func createAnswer(status int, code, msg string) *httpjson.Answer {
	b := map[string]any{"error": code}
	if msg != "" {
		b["message"] = msg
	}
	return &httpjson.Answer{Status: status, Body: b}
}
func createRefusal(err error) *httpjson.Answer {
	var r *nodecreate.Refusal
	if !errors.As(err, &r) {
		return createAnswer(500, "INTERNAL_ERROR", "Internal server error")
	}
	switch r.Code {
	case "CONFLICT", "REFERENCED":
		return createAnswer(409, r.Code, r.Message)
	case "INVALID_ENGINES":
		a := createAnswer(400, r.Code, r.Message)
		a.Body["path"] = []string{r.Field}
		return a
	case "CORE_VERSION_NOT_LISTED":
		a := createAnswer(400, r.Code, r.Message)
		a.Body["problems"] = r.Problems
		return a
	case "ARTIFACT_URL_REQUIRED", "UNVERIFIED_ARTIFACT", "RELEASE_UNAVAILABLE":
		return createAnswer(409, "REQUEST_REJECTED", r.Message)
	default:
		return createAnswer(500, "INTERNAL_ERROR", "Internal server error")
	}
}

func registerCreateNode(api huma.API, w nodeCreateWriter, origin string, publicIP func(context.Context) string, alerts alerter) {
	op := huma.Operation{OperationID: "createNode", Method: http.MethodPost, Path: "/api/nodes", DefaultStatus: 201, Summary: "Register a node and issue its one-time installation materials", Tags: []string{"nodes"}}
	schema := &huma.Schema{Type: "object", Required: []string{"name", "address"}, Properties: map[string]*huma.Schema{}}
	for _, k := range strings.Fields("name address protocol countryCode regionId domain") {
		schema.Properties[k] = &huma.Schema{Type: "string"}
	}
	for _, k := range strings.Fields("coreVersions coreRecipes hardening dns") {
		schema.Properties[k] = &huma.Schema{Type: "object"}
	}
	schema.Properties["intendedEngines"] = &huma.Schema{Type: "array", Items: &huma.Schema{Type: "string"}}
	schema.Properties["maxUsers"] = &huma.Schema{Type: "integer"}
	schema.Properties["singboxEngine"] = &huma.Schema{Type: "boolean"}
	schema.Properties["consumptionMultiplier"] = &huma.Schema{Type: "number"}
	op.RequestBody = &huma.RequestBody{Content: map[string]*huma.MediaType{"application/json": {Schema: schema}}}
	huma.Register(api, op, func(ctx context.Context, _ *struct{}) (*createNodeReply, error) {
		raw, ok := httpjson.ParsedJSON(ctx)
		if !ok {
			return nil, createAnswer(500, "INTERNAL_ERROR", "Internal server error")
		}
		if len(raw) == 0 {
			var c httpjson.Check
			c.Issue(httpjson.BodyTypeIssue("object", []any{}, httpjson.AbsentBody{}))
			return nil, httpjson.Refused(400, c.Refusal())
		}
		in, err := nodeinput.Parse(raw)
		if err != nil {
			var v *nodeinput.ValidationError
			if !errors.As(err, &v) {
				return nil, createRefusal(err)
			}
			a := createAnswer(400, "VALIDATION_ERROR", "Invalid input")
			a.Body["issues"] = v.Issues
			return nil, a
		}
		p, ok := kernel.ActingPrincipal(ctx)
		if in.CoreRecipes != nil && (!ok || p.Token != nil || p.Role != "admin") {
			return nil, createAnswer(403, "ADMIN_SESSION_REQUIRED", "")
		}
		panelURL := origin
		if panelURL == "" {
			return nil, createAnswer(503, "PANEL_ORIGIN_UNAVAILABLE", "Panel origin unavailable")
		}
		if publicIP != nil {
			ctx = context.WithValue(ctx, panelIPContextKey{}, publicIP(ctx))
		}
		result, err := w.Create(ctx, in, panelURL)
		if err != nil {
			return nil, createRefusal(err)
		}
		if result.Materials.CABootstrapped && alerts != nil {
			alerts.Alert("🔑 *Panel CA bootstrapped*\nEvery existing node must be re-installed with the new bootstrap token.")
		}
		out := &createNodeReply{CacheControl: "private, no-store"}
		out.Body.PublicNode = nodes.CreatedNode(result.Node)
		out.Body.Payload = result.Materials.Payload
		b := result.Materials.Bootstrap
		out.Body.Bootstrap = installTicketReply{Token: b.Token, ExpiresAt: httpjson.ISO(b.ExpiresAt), Command: b.Command, PayloadOnly: b.PayloadOnly}
		return out, nil
	})
}
