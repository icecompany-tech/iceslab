package geosets

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humago"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/clientip"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/httpjson"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/routing/edits"
	"io"
	"math"
	"mime"
	"mime/multipart"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"regexp"
	"strings"
	"time"
)

type tagsInput struct {
	ID    string `path:"id"`
	query url.Values
}

// Resolve keeps the query as it came: zod tells empty from absent.
func (i *tagsInput) Resolve(ctx huma.Context) []error {
	i.query = httpjson.ParseQuery(ctx.URL().RawQuery)
	return nil
}

type tagsOutput struct{ Body Tags }

// Register adds the route, at the old address.
func Register(api huma.API, r *Reader) {
	huma.Register(api, huma.Operation{
		OperationID: "listGeoSetTags", Method: http.MethodGet, Path: "/api/geo-sets/{id}/tags",
		Parameters: []*huma.Param{httpjson.StringParam("q", false), {Name: "limit", In: "query", Schema: &huma.Schema{Type: "integer"}}},
		Summary:    "The tags of a geo set's verified version", Tags: []string{"geo-sets"},
	}, func(ctx context.Context, in *tagsInput) (*tagsOutput, error) {
		id, refusal := httpjson.ParseUUID("id", in.ID)
		if refusal != nil {
			return nil, httpjson.Refused(http.StatusBadRequest, refusal)
		}
		var c httpjson.Check
		q, limit := in.query.Get("q"), 50
		if len(in.query["q"]) > 1 {
			c.Issue(map[string]any{"expected": "string", "code": "invalid_type", "path": []string{"q"}, "message": "Invalid input: expected string, received array"})
		} else if in.query.Has("q") {
			c.Length("q", q, 0, 64)
		}
		if in.query.Has("limit") {
			lo, hi := 1.0, 2000.0
			if n, ok := c.Number("limit", strings.Join(in.query["limit"], ","), httpjson.NumberRules{Int: true, Min: &lo, Max: &hi}); ok {
				limit = int(n)
			}
		}
		if rf := c.Refusal(); rf != nil {
			return nil, httpjson.Refused(http.StatusBadRequest, rf)
		}
		tags, err := r.Tags(ctx, id, q, limit)
		var rf *kernel.Refusal
		if errors.As(err, &rf) {
			switch rf.Code {
			case CodeNotFound:
				return nil, httpjson.MissingID("geo set", in.ID)
			case CodeNotVerified:
				return nil, httpjson.Refused(http.StatusConflict, rf)
			}
		}
		if err != nil {
			return nil, err
		}
		return &tagsOutput{Body: tags}, nil
	})
}

type fileInput struct{ req *http.Request }

func (i *fileInput) Resolve(ctx huma.Context) []error { i.req, _ = humago.Unwrap(ctx); return nil }

type replaceFileInput struct {
	ID  string `path:"id"`
	req *http.Request
}

func (i *replaceFileInput) Resolve(ctx huma.Context) []error {
	i.req, _ = humago.Unwrap(ctx)
	return nil
}

type geoOut struct{ Body any }

func failWrite(e error) *httpjson.Answer {
	var r *kernel.Refusal
	if !errors.As(e, &r) {
		return edits.Failure(e)
	}
	s := 409
	switch r.Code {
	case "NOT_FOUND":
		s = 404
	case "GEO_SET_INVALID":
		s = 400
	}
	return httpjson.Refused(s, r)
}
func readUpload(r *http.Request) (Upload, map[string]string, error) {
	var f Upload
	fields := map[string]string{}
	typ, p, e := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if e != nil || typ != "multipart/form-data" || p["boundary"] == "" {
		return f, nil, invalid("file", `send the file as multipart/form-data, field "file"`)
	}
	body := http.MaxBytesReader(nil, r.Body, fileLimit+256*1024)
	defer func() { _ = body.Close() }()
	reader := multipart.NewReader(body, p["boundary"])
	files, text := 0, 0
	for {
		part, e := reader.NextPart()
		if errors.Is(e, io.EOF) {
			break
		}
		if e != nil {
			var tooBig *http.MaxBytesError
			if errors.As(e, &tooBig) {
				return f, nil, invalid("too-large", "the file is larger than 64 MB")
			}
			return f, nil, invalid("file", "invalid multipart body")
		}
		name := part.FormName()
		if filename := part.FileName(); filename != "" {
			files++
			if files > 1 {
				return f, nil, invalid("file", "only one file is allowed")
			}
			b, err := io.ReadAll(io.LimitReader(part, fileLimit+1))
			if len(b) > fileLimit {
				return f, nil, invalid("too-large", "the file is larger than 64 MB")
			}
			if err != nil {
				return f, nil, invalid("file", "could not read the file")
			}
			if name == "file" {
				f.Bytes, f.Filename = b, filename
			}
		} else {
			text++
			if text > 5 {
				return f, nil, invalid("file", "too many multipart fields")
			}
			b, err := io.ReadAll(io.LimitReader(part, 257))
			if err != nil || len(b) > 256 {
				return f, nil, invalid("file", "multipart field exceeds 256 bytes")
			}
			fields[name] = string(b)
		}
	}
	if f.Filename == "" {
		return f, nil, invalid("file", `no file in the request (field "file")`)
	}
	f.SHA256 = fields["sha256"]
	return f, fields, nil
}
func geoInput(c *edits.Input, action string) (command, *httpjson.Answer) {
	out := command{action: action}
	obj := c.Object
	text := func(o map[string]any, k string, p []any, required bool, min, max int) *string {
		v, ok := o[k]
		if !ok && !required {
			return nil
		}
		if !ok {
			v = httpjson.AbsentBody{}
		}
		return c.Text(v, append(p, k), false, min, max, "", "")
	}
	enum := func(o map[string]any, k string, p []any, required bool, opts ...string) *string {
		v, ok := o[k]
		if !ok && !required {
			return nil
		}
		s, _ := v.(string)
		for _, x := range opts {
			if s == x {
				return &s
			}
		}
		c.Issue(map[string]any{"code": "invalid_value", "values": opts, "path": append(p, k), "message": "Invalid option: expected one of " + strings.Join(quoted(opts), "|")})
		return nil
	}
	create := action == "create"
	if action == "rollout" {
		if v := text(obj, "version", nil, true, 1, 64); v != nil {
			out.version = *v
		}
	} else {
		out.change.Name = text(obj, "name", nil, create, 0, 64)
		var p []any
		if create {
			if k := enum(obj, "kind", nil, true, "geosite", "geoip"); k != nil {
				out.kind = *k
			}
			value := edits.Value(obj, "source")
			var ok bool
			obj, ok = value.(map[string]any)
			p = []any{"source"}
			if !ok {
				c.Type("object", p, value)
			} else {
				enum(obj, "type", p, true, "url")
			}
		}
		if obj != nil {
			out.change.URL = text(obj, "url", p, create, 1, 2048)
			out.change.SHA256Source = enum(obj, "sha256Source", p, create, "sidecar", "manual")
			out.change.SHA256 = text(obj, "sha256", p, false, 0, 64)
			if v, ok := obj["refreshHours"]; ok {
				path := append(p, "refreshHours")
				n, ok := v.(json.Number)
				if !ok {
					c.Type("number", path, v)
				} else {
					val, err := n.Float64()
					switch {
					case err != nil || math.Trunc(val) != val:
						c.Type("int", path, v)
					case val < 1 || val > 720:
						lo := val < 1
						kind, key, bound, msg := "too_big", "maximum", 720, "Too big: expected number to be <=720"
						if lo {
							kind, key, bound, msg = "too_small", "minimum", 1, "Too small: expected number to be >=1"
						}
						c.Issue(map[string]any{"origin": "number", "code": kind, key: bound, "inclusive": true, "path": path, "message": msg})
					default:
						x := int32(val)
						out.change.RefreshHours = &x
					}
				}
			}
		}
	}
	if err := c.Failure(); err != nil {
		return command{}, err
	}
	return out, nil
}
func quoted(v []string) []string {
	a := make([]string, 0, len(v))
	for _, s := range v {
		a = append(a, fmt.Sprintf("%q", s))
	}
	return a
}
func RegisterWrites(api, uploads huma.API, w *Writer) {
	base := "/api/geo-sets"
	type item struct {
		ID string `path:"id"`
	}
	run := func(ctx context.Context, c command, raw string) (*geoOut, error) {
		if raw != "" {
			id, r := httpjson.ParseUUID("id", raw)
			if r != nil {
				return nil, httpjson.Refused(400, r)
			}
			c.id, c.rawID = id, raw
		}
		v, e := w.execute(ctx, c)
		if e != nil {
			return nil, failWrite(e)
		}
		return &geoOut{Body: v}, nil
	}
	input := func(ctx context.Context, action, raw string) (*geoOut, error) {
		if raw != "" {
			if _, r := httpjson.ParseUUID("id", raw); r != nil {
				return nil, httpjson.Refused(400, r)
			}
		}
		c, e := edits.Read(ctx)
		if e != nil {
			return nil, fmt.Errorf("read geo edit: %w", e)
		}
		cmd, err := geoInput(c, action)
		if err != nil {
			return nil, err
		}
		return run(ctx, cmd, raw)
	}
	op := func(id, m, path string, status int) huma.Operation {
		return huma.Operation{OperationID: id, Method: m, Path: base + path, DefaultStatus: status, Tags: []string{"geo-sets"}}
	}
	huma.Register(api, op("createGeoSet", "POST", "", 202), func(ctx context.Context, _ *struct{}) (*geoOut, error) { return input(ctx, "create", "") })
	huma.Register(api, op("patchGeoSet", "PATCH", "/{id}", 200), func(ctx context.Context, i *item) (*geoOut, error) { return input(ctx, "patch", i.ID) })
	huma.Register(api, op("rolloutGeoSet", "POST", "/{id}/rollout", 202), func(ctx context.Context, i *item) (*geoOut, error) { return input(ctx, "rollout", i.ID) })
	huma.Register(api, op("refreshGeoSet", "POST", "/{id}/refresh", 202), func(ctx context.Context, i *item) (*geoOut, error) { return run(ctx, command{action: "refresh"}, i.ID) })
	huma.Register(api, op("deleteGeoSet", "DELETE", "/{id}", 204), func(ctx context.Context, i *item) (*struct{}, error) {
		_, e := run(ctx, command{action: "delete"}, i.ID)
		return nil, e
	})
	huma.Register(uploads, op("uploadGeoSet", "POST", "/upload", 202), func(ctx context.Context, i *fileInput) (*geoOut, error) {
		f, fields, e := readUpload(i.req)
		if e != nil {
			return nil, failWrite(e)
		}
		k, name := fields["kind"], fields["name"]
		if k != "geoip" && k != "geosite" {
			return nil, failWrite(invalid("kind", "kind is geosite or geoip"))
		}
		return run(ctx, command{action: "upload", kind: k, file: f, change: Change{Name: &name}}, "")
	})
	huma.Register(uploads, op("replaceGeoSetFile", "PUT", "/{id}/file", 202), func(ctx context.Context, i *replaceFileInput) (*geoOut, error) {
		if _, r := httpjson.ParseUUID("id", i.ID); r != nil {
			return nil, httpjson.Refused(400, r)
		}
		f, _, e := readUpload(i.req)
		if e != nil {
			return nil, failWrite(e)
		}
		return run(ctx, command{action: "replace", file: f}, i.ID)
	})
	paths := api.OpenAPI().Paths
	paths[base].Post = documentGeoWrite(paths[base].Post, geoCreateBody())
	paths[base+"/{id}"].Patch = documentGeoWrite(paths[base+"/{id}"].Patch, geoPatchBody())
	paths[base+"/{id}/rollout"].Post = documentGeoWrite(paths[base+"/{id}/rollout"].Post, geoRolloutBody())
	paths[base+"/upload"].Post = documentGeoWrite(paths[base+"/upload"].Post, geoUploadBody())
	paths[base+"/{id}/file"].Put = documentGeoWrite(paths[base+"/{id}/file"].Put, geoReplaceFileBody())
}

// The JSON parser middleware consumes these request bodies before Huma's
// handler runs. Copy the registered operation, as node writes do, so the
// generated operator OpenAPI still describes the real wire contract.
func documentGeoWrite(op *huma.Operation, body *huma.RequestBody) *huma.Operation {
	documented := *op
	documented.RequestBody = body
	return &documented
}

func geoJSONBody(schema *huma.Schema) *huma.RequestBody {
	return &huma.RequestBody{Required: true, Content: map[string]*huma.MediaType{"application/json": {Schema: schema}}}
}

func geoString(max int) *huma.Schema {
	return &huma.Schema{Type: "string", MinLength: new(1), MaxLength: &max}
}

func geoNameString() *huma.Schema {
	return &huma.Schema{Type: "string", MinLength: new(1), MaxLength: new(32), Pattern: `^[a-z0-9-]{1,32}$`}
}

func geoSHAString() *huma.Schema {
	return &huma.Schema{Type: "string", MaxLength: new(64), Pattern: `^[a-fA-F0-9]{64}$`}
}

func geoSourceSchema() *huma.Schema {
	one := 1.0
	sevenTwenty := 720.0
	properties := map[string]*huma.Schema{
		"type":         {Type: "string", Enum: []any{"url"}},
		"url":          {Type: "string", MinLength: new(1), MaxLength: new(2048)},
		"sha256Source": {Type: "string", Enum: []any{"sidecar", "manual"}},
		"sha256":       geoSHAString(),
		"refreshHours": {Type: "integer", Minimum: &one, Maximum: &sevenTwenty},
	}
	variant := func(source string, requireSHA bool) *huma.Schema {
		required := []string{"type", "url", "sha256Source"}
		if requireSHA {
			required = append(required, "sha256")
		}
		variantProperties := make(map[string]*huma.Schema, len(properties))
		for name, schema := range properties {
			variantProperties[name] = schema
		}
		variantProperties["sha256Source"] = &huma.Schema{Type: "string", Enum: []any{source}}
		return &huma.Schema{Type: "object", Required: required, AdditionalProperties: false, Properties: variantProperties}
	}
	return &huma.Schema{Type: "object", Required: []string{"type", "url", "sha256Source"}, Properties: properties, OneOf: []*huma.Schema{variant("sidecar", false), variant("manual", true)}}
}

func geoCreateBody() *huma.RequestBody {
	return geoJSONBody(&huma.Schema{
		Type: "object", Required: []string{"name", "kind", "source"}, AdditionalProperties: false,
		Properties: map[string]*huma.Schema{
			"name":   geoNameString(),
			"kind":   {Type: "string", Enum: []any{"geosite", "geoip"}},
			"source": geoSourceSchema(),
		},
	})
}

func geoPatchBody() *huma.RequestBody {
	properties := map[string]*huma.Schema{
		"name":         geoNameString(),
		"url":          {Type: "string", MinLength: new(1), MaxLength: new(2048)},
		"sha256Source": {Type: "string", Enum: []any{"sidecar", "manual"}},
		"sha256":       geoSHAString(),
		"refreshHours": {Type: "integer", Minimum: new(1.0), Maximum: new(720.0)},
	}
	variant := func(source string, requireSHA bool) *huma.Schema {
		required := []string(nil)
		if requireSHA {
			required = []string{"sha256Source", "sha256"}
		}
		variantProperties := make(map[string]*huma.Schema, len(properties))
		for name, schema := range properties {
			variantProperties[name] = schema
		}
		variantProperties["sha256Source"] = &huma.Schema{Type: "string", Enum: []any{source}}
		return &huma.Schema{Type: "object", Required: required, AdditionalProperties: false, Properties: variantProperties}
	}
	return geoJSONBody(&huma.Schema{
		Type: "object", Properties: properties,
		OneOf: []*huma.Schema{variant("sidecar", false), variant("manual", true)},
	})
}

func geoRolloutBody() *huma.RequestBody {
	return geoJSONBody(&huma.Schema{Type: "object", Required: []string{"version"}, AdditionalProperties: false, Properties: map[string]*huma.Schema{"version": geoString(64)}})
}

func geoUploadBody() *huma.RequestBody {
	return &huma.RequestBody{Required: true, Content: map[string]*huma.MediaType{"multipart/form-data": {Schema: &huma.Schema{
		Type: "object", Required: []string{"file", "name", "kind"}, AdditionalProperties: false,
		Properties: map[string]*huma.Schema{
			"file":   {Type: "string", Format: "binary"},
			"name":   geoNameString(),
			"kind":   {Type: "string", Enum: []any{"geosite", "geoip"}},
			"sha256": geoSHAString(),
		},
	}}}}
}

func geoReplaceFileBody() *huma.RequestBody {
	return &huma.RequestBody{Required: true, Content: map[string]*huma.MediaType{"multipart/form-data": {Schema: &huma.Schema{
		Type: "object", Required: []string{"file"}, AdditionalProperties: false,
		Properties: map[string]*huma.Schema{
			"file":   {Type: "string", Format: "binary"},
			"sha256": geoSHAString(),
		},
	}}}}
}

var sideHash = regexp.MustCompile(`(?i)^\s*([0-9a-f]{64})\b`)

type downloadSpec struct {
	URL, Version, Mode, Expected string
	Current                      bool
	ETag, Modified               *string
}
type fetched struct {
	File        File
	NotModified bool
	Broken      string
}

func allowedIP(a netip.Addr) bool {
	return !netip.MustParsePrefix("240.0.0.0/4").Contains(a) && !a.Is4In6() && !netip.MustParsePrefix("64:ff9b::/96").Contains(a) && clientip.IsPublicRoutable(a.String())
}

// Resolve once and dial only the vetted address. The TLS transport retains the original server name.
func geoClient() *http.Client {
	return geoClientFor(checkURL, allowedIP)
}

func geoClientFor(check func(string) error, allowed func(netip.Addr) bool) *http.Client {
	t := &http.Transport{MaxIdleConns: 4, IdleConnTimeout: 30 * time.Second, TLSHandshakeTimeout: 15 * time.Second, ResponseHeaderTimeout: 60 * time.Second, DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
		h, p, e := net.SplitHostPort(addr)
		if e != nil {
			return nil, errors.New("invalid download address")
		}
		ips, e := net.DefaultResolver.LookupNetIP(ctx, "ip", h)
		if e != nil || len(ips) == 0 {
			return nil, errors.New("download host could not be resolved")
		}
		for _, a := range ips {
			if !allowed(a.Unmap()) {
				return nil, errors.New("download host is not public")
			}
		}
		var dial net.Dialer
		for _, a := range ips {
			if c, e := dial.DialContext(ctx, network, net.JoinHostPort(a.String(), p)); e == nil {
				return c, nil
			}
		}
		return nil, errors.New("could not connect to download host")
	}}
	return &http.Client{Transport: t, CheckRedirect: func(r *http.Request, via []*http.Request) error {
		if len(via) > 3 {
			return errors.New("too many download redirects")
		}
		return check(r.URL.String())
	}}
}

const ruleSourceLimit = 1 << 20

func fetchRuleSource(ctx context.Context, client *http.Client, address, geoKind string) ruleDownload {
	broken := func(reason string) ruleDownload { return ruleDownload{broken: reason} }
	if CheckRuleURL(address) != nil {
		return broken(ErrRuleURL.Error())
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		return broken(ErrRuleURL.Error())
	}
	resp, err := client.Do(req)
	if err != nil {
		return broken("could not read list source")
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return broken(fmt.Sprintf("list source returned HTTP %d", resp.StatusCode))
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, ruleSourceLimit+1))
	if err != nil {
		return broken("could not read list source")
	}
	if len(raw) > ruleSourceLimit {
		return broken("list source exceeds size limit")
	}
	return parseRuleSource(raw, geoKind)
}

func fetch(ctx context.Context, client *http.Client, s downloadSpec) fetched {
	bad := func(s string) fetched { return fetched{Broken: s} }
	get := func(address string, cap int64, timeout time.Duration, etag, last *string) ([]byte, http.Header, int, error) {
		if e := checkURL(address); e != nil {
			return nil, nil, 0, errors.New("download URL is not allowed")
		}
		ctx, cancel := context.WithTimeout(ctx, timeout)
		defer cancel()
		req, e := http.NewRequestWithContext(ctx, "GET", address, nil)
		if e != nil {
			return nil, nil, 0, errors.New("invalid download request")
		}
		if etag != nil {
			req.Header.Set("If-None-Match", *etag)
		}
		if last != nil {
			req.Header.Set("If-Modified-Since", *last)
		}
		res, e := client.Do(req)
		if e != nil {
			return nil, nil, 0, errors.New("download failed")
		}
		defer func() { _ = res.Body.Close() }()
		if res.StatusCode < 200 || res.StatusCode >= 300 {
			return nil, res.Header, res.StatusCode, nil
		}
		if res.ContentLength > cap {
			return nil, nil, 0, errors.New("file exceeds size limit")
		}
		data, e := io.ReadAll(io.LimitReader(res.Body, cap+1))
		if e != nil {
			return nil, nil, 0, errors.New("could not read file")
		}
		if int64(len(data)) > cap {
			return nil, nil, 0, errors.New("file exceeds size limit")
		}
		return data, res.Header, res.StatusCode, nil
	}
	raw, h, status, e := get(s.URL, fileLimit, 10*time.Minute, s.ETag, s.Modified)
	if e != nil {
		return bad(e.Error())
	}
	if status == 304 && s.Current && s.Version == "" {
		return fetched{NotModified: true}
	}
	if status < 200 || status >= 300 {
		return bad(fmt.Sprintf("download failed: HTTP %d", status))
	}
	exp := s.Expected
	if s.Mode == "sidecar" {
		b, _, status, e := get(s.URL+".sha256sum", 4096, time.Minute, nil, nil)
		if e != nil {
			return bad("sidecar sha256 not read")
		}
		if status < 200 || status >= 300 {
			return bad(fmt.Sprintf("sidecar sha256 not read: HTTP %d", status))
		}
		m := sideHash.FindSubmatch(b[:min(len(b), 512)])
		if len(m) != 2 {
			return bad("sidecar does not start with a sha256")
		}
		exp = string(m[1])
	}
	if exp == "" {
		return bad("sha256 is set to manual and none was given")
	}
	str := func(k string) *string {
		v := h.Get(k)
		if v == "" {
			return nil
		}
		return &v
	}
	return fetched{File: File{Bytes: raw, Version: s.Version, ExpectedSHA: strings.ToLower(exp), ETag: str("ETag"), LastModified: str("Last-Modified")}}
}
