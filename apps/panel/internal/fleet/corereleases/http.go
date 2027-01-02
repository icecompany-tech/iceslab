package corereleases

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/clientip"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/httpjson"
	"github.com/jackc/pgx/v5/pgxpool"
)

const base = "/api/core-releases"

func RegisterRecipeSelections(api huma.API, db *pgxpool.Pool) {
	registerRecipeSelections(api, &Store{db: db})
}

type langInput struct{ lang []string }

func (i *langInput) Resolve(c huma.Context) []error {
	i.lang = httpjson.ParseQuery(c.URL().RawQuery)["lang"]
	return nil
}
func locale(v []string) (string, error) {
	if len(v) == 0 {
		return "ru", nil
	}
	if len(v) == 1 && (v[0] == "en" || v[0] == "ru") {
		return v[0], nil
	}
	return "", invalid("lang")
}
func answer(e error) *httpjson.Answer {
	var f *failure
	if errors.As(e, &f) {
		b := obj{"error": f.code}
		if f.field != nil {
			b["message"] = *f.field
		}
		return &httpjson.Answer{Status: f.status, Body: b}
	}
	return &httpjson.Answer{Status: 500, Body: obj{"error": "INTERNAL_ERROR", "message": "Internal server error"}}
}

type recipeInput struct {
	Engine string `path:"engine"`
}
type jsonOutput struct{ Body json.RawMessage }
type inventoryOutput struct{ Body []inventoryRow }

func operation(method, path, id string) huma.Operation {
	return huma.Operation{Method: method, Path: path, OperationID: id, Summary: strings.Join(strings.Fields(id), " "), Tags: []string{"core-releases"}}
}

// RegisterReads takes two operator groups. The admin group requires role=admin,
// while the session group also admits limited JWT sessions to catalog choices.
func RegisterReads(admin, session huma.API, s *Store) {
	registerManagedReads(admin, session, s)
	registerUpstream(admin, s)
	for _, route := range []struct {
		group    huma.API
		path, id string
		choices  bool
	}{{admin, base + "/hysteria", "coreHysteriaCatalog", false}, {session, base + "/hysteria/choices", "coreHysteriaChoices", true}} {
		huma.Register(route.group, operation("GET", route.path, route.id), func(ctx context.Context, _ *emptyInput) (*objOutput, error) {
			v, e := s.Hysteria(ctx, route.choices)
			if e != nil {
				return nil, answer(e)
			}
			return &objOutput{Body: v}, nil
		})
	}

	op := operation("GET", base, "coreReleaseInventory")
	op.Parameters = []*huma.Param{httpjson.StringParam("lang", false)}
	huma.Register(admin, op, func(ctx context.Context, in *langInput) (*inventoryOutput, error) {
		l, e := locale(in.lang)
		if e != nil {
			return nil, answer(e)
		}
		r, e := s.Inventory(ctx, l)
		if e != nil {
			return nil, answer(e)
		}
		return &inventoryOutput{Body: r}, nil
	})
	huma.Register(admin, operation("GET", base+"/{engine}/recipe", "coreReleaseRecipe"), func(ctx context.Context, in *recipeInput) (*jsonOutput, error) {
		b, ok := static.Recipes[in.Engine]
		if !ok {
			return nil, answer(invalid("engine"))
		}
		return &jsonOutput{Body: b}, nil
	})
}

type emptyInput struct{}
type objOutput struct{ Body map[string]any }

type catalogInput struct {
	CatalogID     string `path:"catalogId"`
	arch, include []string
}

func (i *catalogInput) Resolve(c huma.Context) []error {
	p := httpjson.ParseQuery(c.URL().RawQuery)
	i.arch = p["arch"]
	i.include = p["includeSources"]
	return nil
}
func optional(v []string, options []string, k string) (string, error) {
	if len(v) == 0 {
		return "", nil
	}
	if len(v) == 1 {
		for _, s := range options {
			if s == v[0] {
				return s, nil
			}
		}
	}
	return "", invalid(k)
}
func validID(k string) bool {
	if managed(k) {
		return true
	}
	_, bad := httpjson.ParseUUID("catalogId", k)
	return bad == nil
}
func registerManagedReads(admin, session huma.API, s *Store) {
	for _, r := range []struct {
		a        huma.API
		id, tail string
		choose   bool
	}{{admin, "coreManagedCatalog", "", false}, {session, "coreManagedChoices", "/choices", true}} {
		op := operation("GET", base+"/{catalogId}"+r.tail, r.id)
		if r.choose {
			op.Parameters = []*huma.Param{httpjson.StringParam("arch", false), httpjson.StringParam("includeSources", false)}
		}
		huma.Register(r.a, op, func(ctx context.Context, in *catalogInput) (*objOutput, error) {
			var arch, include string
			var e error
			if r.choose {
				arch, e = optional(in.arch, arches, "arch")
				if e != nil {
					return nil, answer(e)
				}
				include, e = optional(in.include, []string{"true", "false"}, "includeSources")
				if e != nil {
					return nil, answer(e)
				}
			}
			if !validID(in.CatalogID) {
				return nil, answer(invalid("catalogId"))
			}
			v, e := s.Managed(ctx, in.CatalogID, arch, r.choose, include == "true")
			if e != nil {
				return nil, answer(e)
			}
			return &objOutput{Body: v}, nil
		})
	}
}

type fetchMeta func(context.Context, string, int, string) ([]byte, error)

var gitPath = regexp.MustCompile(`(?i)^/(?:repos/[a-z0-9-]+/[a-z0-9._-]+|repositories/[0-9]+)/releases(?:/(?:latest|[0-9]+|tags/[^/]+))?$`)

func metadataURL(u *url.URL) bool {
	return u != nil && u.Scheme == "https" && strings.EqualFold(u.Host, "api.github.com") && u.User == nil && gitPath.MatchString(u.EscapedPath())
}
func metadataHTTP() fetchMeta {
	dial := net.Dialer{Timeout: 10 * time.Second}
	tr := &http.Transport{DialContext: func(ctx context.Context, network, address string) (net.Conn, error) {
		h, p, e := net.SplitHostPort(address)
		if e != nil || h != "api.github.com" || p != "443" {
			return nil, errors.New("invalid metadata destination")
		}
		ips, e := net.DefaultResolver.LookupNetIP(ctx, "ip", h)
		if e != nil || len(ips) == 0 {
			return nil, errors.New("metadata DNS unavailable")
		}
		for _, ip := range ips {
			if !clientip.IsPublicRoutable(ip.Unmap().String()) {
				return nil, errors.New("invalid metadata address")
			}
		}
		for _, ip := range ips {
			c, e := dial.DialContext(ctx, network, net.JoinHostPort(ip.String(), p))
			if e == nil {
				return c, nil
			}
		}
		return nil, errors.New("metadata connection unavailable")
	}, TLSHandshakeTimeout: 10 * time.Second, ResponseHeaderTimeout: 25 * time.Second, IdleConnTimeout: 45 * time.Second}
	c := &http.Client{Transport: tr, Timeout: 60 * time.Second, CheckRedirect: func(r *http.Request, p []*http.Request) error {
		if len(p) >= 5 || !metadataURL(r.URL) {
			return errors.New("invalid metadata redirect")
		}
		return nil
	}}
	return func(ctx context.Context, raw string, maxBytes int, code404 string) ([]byte, error) {
		u, e := url.Parse(raw)
		if e != nil || !metadataURL(u) {
			return nil, deny(400, "INVALID_RELEASE_SOURCE")
		}
		r, e := http.NewRequestWithContext(ctx, "GET", raw, nil)
		if e != nil {
			return nil, deny(400, "INVALID_RELEASE_SOURCE")
		}
		r.Header.Set("Accept", "application/vnd.github+json")
		res, e := c.Do(r)
		if e != nil {
			return nil, deny(502, "SOURCE_UNAVAILABLE")
		}
		defer func() { _ = res.Body.Close() }()
		if res.StatusCode == 404 && code404 != "" {
			return nil, deny(404, code404)
		}
		if res.StatusCode < 200 || res.StatusCode >= 300 {
			return nil, deny(502, "SOURCE_UNAVAILABLE")
		}
		b, e := io.ReadAll(io.LimitReader(res.Body, int64(maxBytes)+1))
		if e != nil || len(b) > maxBytes || !json.Valid(b) {
			return nil, deny(502, "SOURCE_UNAVAILABLE")
		}
		return b, nil
	}
}
