package app

import (
	"context"
	"errors"
	"fmt"
	"mime"
	"net/http"
	"net/url"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humago"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/access/auth"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/httpjson"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/exitrights"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/contract/productaccess"
)

type productAccessProduct struct {
	ID         uuid.UUID   `json:"id"`
	Version    int64       `json:"version"`
	BindingIDs []uuid.UUID `json:"bindingIds"`
}

// ProductAccessAssignment is the closed legacy wire shape shared by both operator views.
type ProductAccessAssignment struct {
	ID            uuid.UUID  `json:"id"`
	Version       int64      `json:"version"`
	ProductID     uuid.UUID  `json:"productId"`
	UserID        *uuid.UUID `json:"userId,omitempty"`
	SquadID       *uuid.UUID `json:"squadId,omitempty"`
	Denied        bool       `json:"denied"`
	Revoked       bool       `json:"revoked"`
	LeaseVerified *bool      `json:"leaseVerified,omitempty"`
	SharedSource  bool       `json:"sharedSource,omitempty"`
}

type productAccessView struct {
	Products    []productAccessProduct    `json:"products"`
	Assignments []ProductAccessAssignment `json:"assignments"`
}

type availableProductAssignment struct {
	ProductAccessAssignment
	DedicatedSource bool `json:"dedicatedSource,omitempty"`
}

type productAvailabilityView struct {
	Products    []productAccessProduct       `json:"products"`
	Assignments []availableProductAssignment `json:"assignments"`
}

// The published product-access schema is closed. Only the new read exposes
// the source kind. Both use a single snapshot, including private lease state.
func loadProductAvailability(ctx context.Context, pool *pgxpool.Pool, clock kernel.Clock) (productAccessView, map[uuid.UUID]bool, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	var view productAccessView
	marked := make(map[uuid.UUID]bool)
	err := pgx.BeginTxFunc(ctx, pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		policy, err := productaccess.Load(ctx, tx)
		if err != nil {
			return fmt.Errorf("read product access: %w", err)
		}
		private := make(map[uuid.UUID]exitrights.DedicatedOwner)
		for _, a := range policy.Assignments {
			if a.LeaseID != uuid.Nil && a.UserID != uuid.Nil && !productaccess.IsSharedTicket(a.LeaseID) {
				private[a.LeaseID] = dedicatedOwner(a)
			}
		}
		dedicated, err := exitrights.DedicatedAssignments(ctx, tx, private)
		if err != nil {
			return fmt.Errorf("classify dedicated assignments: %w", err)
		}
		for _, a := range policy.Assignments {
			if _, ok := dedicated[a.LeaseID]; !ok {
				continue
			}
			if private[a.LeaseID] != dedicatedOwner(a) {
				return productaccess.ErrConflict
			}
			marked[a.ID] = true
		}
		view, err = readProductAccess(ctx, tx, policy, clock)
		if err != nil {
			return err
		}
		for i := range view.Assignments {
			if marked[view.Assignments[i].ID] {
				view.Assignments[i].LeaseVerified = new(false)
			}
		}
		return nil
	})
	if err != nil {
		return productAccessView{}, nil, fmt.Errorf("read product availability: %w", err)
	}
	return view, marked, nil
}

type productAccessResult struct {
	Version int64  `json:"version"`
	Status  string `json:"status" enum:"queued"`
}

func operatorChangeGroup(api huma.API, p Parts, origin string) *huma.Group {
	private := huma.NewGroup(api)
	private.UseMiddleware(func(ctx huma.Context, next func(huma.Context)) {
		ctx.SetHeader("Cache-Control", "private, no-store")
		next(ctx)
	})
	admin := authenticatedGroup(private, p.Auth, nil, coreReleaseAdmin)
	admin.UseMiddleware(productAccessGuard(origin))
	return admin
}

func registerProductAccess(api huma.API, p Parts, pool *pgxpool.Pool, writers *operatorWriters, origin string, clock kernel.Clock) {
	admin := operatorChangeGroup(api, p, origin)
	registerAWGPeerGrants(api, admin, p, pool, clock)
	registerAWGPorts(api, admin, p, pool, clock)
	registerNativeGREPairs(api, admin, p, pool, clock)
	registerDedicatedPreview(admin, pool, clock)
	registerDedicatedAssignments(api, admin, p, pool, writers, clock)
	type readReply struct{ Body productAccessView }
	huma.Register(admin, huma.Operation{
		OperationID: "getProductAccess", Method: http.MethodGet, Path: "/api/product-access", Tags: []string{"product-access"},
	}, func(ctx context.Context, _ *struct{}) (*readReply, error) {
		view, _, err := loadProductAvailability(ctx, pool, clock)
		if err != nil {
			return nil, productAccessError(err)
		}
		return &readReply{Body: view}, nil
	})
	type availableReply struct{ Body productAvailabilityView }
	huma.Register(admin, huma.Operation{
		OperationID: "getProductAccessAvailability", Method: http.MethodGet, Path: "/api/product-access/availability", Tags: []string{"product-access"},
		Summary:  "Read product assignments including dedicated exit reservations",
		Security: []map[string][]string{{"OperatorCookie": {}}},
		Responses: map[string]*huma.Response{
			"401": dedicatedPreviewError("Session required"),
			"403": dedicatedPreviewError("Administrator cookie session required"),
			"409": dedicatedPreviewError("Product access changed", "PRODUCT_ACCESS_CHANGED"),
			"429": dedicatedRateLimitError(),
			"500": dedicatedPreviewError("Unable to read product availability", "INTERNAL_ERROR"),
			"503": dedicatedPreviewError("Session check unavailable"),
		},
	}, func(ctx context.Context, _ *struct{}) (*availableReply, error) {
		view, marked, err := loadProductAvailability(ctx, pool, clock)
		if err != nil {
			return nil, productAccessError(err)
		}
		items := make([]availableProductAssignment, 0, len(view.Assignments))
		for _, a := range view.Assignments {
			items = append(items, availableProductAssignment{ProductAccessAssignment: a, DedicatedSource: marked[a.ID]})
		}
		return &availableReply{Body: productAvailabilityView{Products: view.Products, Assignments: items}}, nil
	})

	type writeReply struct{ Body productAccessResult }
	for _, route := range []struct {
		path, operation      string
		assignment, personal bool
	}{
		{"/api/product-access/products/{id}", "putProductAccessProduct", false, false},
		{"/api/product-access/assignments/{id}", "putProductAccessAssignment", true, false},
		{"/api/product-access/assignments/{id}/personal-source", "putProductPersonalSource", false, true},
	} {
		huma.Register(admin, huma.Operation{
			OperationID: route.operation, Method: http.MethodPut, Path: route.path, Tags: []string{"product-access"}, MaxBodyBytes: httpjson.BodyLimit,
		}, func(ctx context.Context, in *productAccessInput) (*writeReply, error) {
			var change productAccessChange
			var ok bool
			if route.personal {
				change, ok = parsePersonalChange(in)
			} else {
				change, ok = parseProductAccess(in, route.assignment)
			}
			if !ok {
				return nil, productAccessError(productaccess.ErrInvalid)
			}
			version, err := writeProductAccess(ctx, pool, p, writers, clock, change)
			if err != nil {
				return nil, productAccessError(err)
			}
			return &writeReply{Body: productAccessResult{Version: version, Status: "queued"}}, nil
		})
		path := api.OpenAPI().Paths[route.path]
		body := productAccessSchema(route.assignment)
		if route.personal {
			body = personalChangeSchema()
		}
		path.Put = documentNodeWrite(path.Put, body)
	}
}

func productAccessGuard(panelOrigin string) func(huma.Context, func(huma.Context)) {
	origin := ""
	if u, err := url.Parse(panelOrigin); err == nil && u.Host != "" && (u.Scheme == "http" || u.Scheme == "https") {
		origin = u.Scheme + "://" + u.Host
	}
	return func(ctx huma.Context, next func(huma.Context)) {
		req, w := humago.Unwrap(ctx)
		if auth.CredentialsOf(req).Cookie == "" || len(req.Header.Values("Authorization")) != 0 {
			httpjson.Write(w, http.StatusForbidden, map[string]string{"error": "ADMIN_SESSION_REQUIRED"})
			return
		}
		if req.Method == http.MethodPut || req.Method == http.MethodPost {
			if values := req.Header.Values("Origin"); origin == "" || len(values) != 1 || values[0] != origin {
				httpjson.Write(w, http.StatusForbidden, map[string]string{"error": "SAME_ORIGIN_REQUIRED"})
				return
			}
			content, _, err := mime.ParseMediaType(req.Header.Get("Content-Type"))
			if err != nil || content != "application/json" || len(req.Header.Values("Content-Type")) != 1 || req.Header.Get("Content-Encoding") != "" {
				httpjson.Write(w, http.StatusUnsupportedMediaType, map[string]string{"error": "JSON_REQUIRED"})
				return
			}
		}
		next(ctx)
	}
}

func productAccessError(err error) *httpjson.Answer {
	switch {
	case errors.Is(err, productaccess.ErrInvalid):
		return createAnswer(http.StatusBadRequest, "INVALID_PRODUCT_ACCESS", "Invalid product access")
	case errors.Is(err, productaccess.ErrConflict):
		return createAnswer(http.StatusConflict, "PRODUCT_ACCESS_CHANGED", "Reload product access before editing")
	case errors.Is(err, productaccess.ErrNotFound):
		return createAnswer(http.StatusNotFound, "NOT_FOUND", "Product access target not found")
	default:
		return createAnswer(http.StatusInternalServerError, "INTERNAL_ERROR", "Internal server error")
	}
}

func readProductAccess(ctx context.Context, tx pgx.Tx, policy *productaccess.Policy, clock kernel.Clock) (productAccessView, error) {
	// For a shared ticket the operator sees confirmation only after the
	// same current ACK check used by the subscription projection.
	for _, a := range policy.Assignments {
		if productaccess.IsSharedTicket(a.LeaseID) && !a.Revoked {
			projected := *policy
			if err := projectPersonalSources(ctx, tx, &projected, clock.Now()); err != nil {
				return productAccessView{}, err
			}
			policy = &projected
			break
		}
	}
	out := productAccessView{Products: []productAccessProduct{}, Assignments: []ProductAccessAssignment{}}
	index := make(map[uuid.UUID]int)
	for _, b := range policy.Bindings {
		i, found := index[b.ProductID]
		if !found {
			i = len(out.Products)
			index[b.ProductID] = i
			out.Products = append(out.Products, productAccessProduct{
				ID: b.ProductID, Version: policy.ProductVersion(b.ProductID), BindingIDs: []uuid.UUID{},
			})
		}
		if b.Active {
			out.Products[i].BindingIDs = append(out.Products[i].BindingIDs, b.BindingID)
		}
	}
	for _, a := range policy.Assignments {
		item := ProductAccessAssignment{
			ID: a.ID, Version: a.Version, ProductID: a.ProductID, Denied: a.Denied, Revoked: a.Revoked,
		}
		if a.UserID != uuid.Nil {
			item.UserID = &a.UserID
		} else {
			item.SquadID = &a.SquadID
		}
		if a.LeaseID != uuid.Nil || a.LeaseVersion != 0 {
			item.LeaseVerified = new(false)
			item.SharedSource = productaccess.IsSharedTicket(a.LeaseID)
			now := clock.Now()
			if a.LeaseID != uuid.Nil && a.LeaseVersion > 0 && a.UserID != uuid.Nil && !a.Denied && !a.Revoked && (a.ExpiresAt.IsZero() || a.ExpiresAt.After(now)) {
				if productaccess.IsSharedTicket(a.LeaseID) {
					*item.LeaseVerified = a.PersonalBindingID != uuid.Nil && a.PersonalUntil > now.UnixMilli()
					out.Assignments = append(out.Assignments, item)
					continue
				}
				verified, err := exitrights.VerifyAssignment(ctx, tx, a.LeaseID, a.LeaseVersion, a.ProductID, a.UserID, now)
				if err != nil {
					return productAccessView{}, fmt.Errorf("verify product access lease: %w", err)
				}
				item.LeaseVerified = &verified
			}
		}
		out.Assignments = append(out.Assignments, item)
	}
	return out, nil
}
