package corereleases

import (
	"context"
	"errors"
	"github.com/danielgtaylor/huma/v2"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/httpjson"
)

type rootWrite struct{ langInput }
type writeEntryOutput struct{ Body inventoryRow }
type pubInput struct {
	ID string `path:"id"`
}

func body(ctx context.Context, short bool) (any, error) {
	if short {
		b, _ := httpjson.ParsedJSON(ctx)
		if len(b) > 16*1024 {
			return nil, &httpjson.Answer{Status: 413, Body: obj{"error": "REQUEST_REJECTED", "message": "Request body is too large"}}
		}
	}
	v, ok := httpjson.ParsedBody(ctx)
	if !ok {
		return nil, answer(errors.New("body parser unavailable"))
	}
	return v, nil
}
func registerWriteOps(method, path, id string) huma.Operation {
	return operation(method, path, id)
}

func documentCoreReleaseWrite(api huma.API, op huma.Operation) {
	paths := api.OpenAPI().Paths
	path := paths[op.Path]
	documented := func(current *huma.Operation) *huma.Operation {
		copy := *current
		copy.RequestBody = &huma.RequestBody{Required: true, Content: map[string]*huma.MediaType{"application/json": {Schema: coreReleaseRequestSchema(op.OperationID)}}}
		return &copy
	}
	switch op.Method {
	case "POST":
		path.Post = documented(path.Post)
	case "PUT":
		path.Put = documented(path.Put)
	}
}

func coreReleaseRequestSchema(id string) *huma.Schema {
	stringField := func(max int) *huma.Schema { return &huma.Schema{Type: "string", MaxLength: &max} }
	version := &huma.Schema{Type: "string", MaxLength: new(64), Pattern: `^[0-9]{1,6}\.[0-9]{1,6}\.[0-9]{1,6}(?:-[0-9A-Za-z.]+)?$`}
	arch := &huma.Schema{Type: "string", Enum: []any{"amd64", "arm64", "armv7"}}
	arches := &huma.Schema{Type: "array", MinItems: new(1), MaxItems: new(3), Items: arch}
	visibility := &huma.Schema{Type: "string", Enum: []any{"always", "auto", "hidden"}}
	const slug = `[A-Za-z0-9][A-Za-z0-9-]*/[A-Za-z0-9][A-Za-z0-9._-]*`
	const github = `[Hh][Tt][Tt][Pp][Ss]://[Gg][Ii][Tt][Hh][Uu][Bb]\.[Cc][Oo][Mm]/`
	repository := &huma.Schema{Type: "string", MaxLength: new(2048), Description: "Owner/repository or a GitHub HTTPS repository URL. The normalized name is limited to 165 characters.", Pattern: `^(?:` + slug + `|` + github + slug + `/?(?:[?#].*)?)$`}
	interval := &huma.Schema{Type: "integer", Enum: []any{1, 6, 24}}
	base := func(properties map[string]*huma.Schema, required []string, strict bool) *huma.Schema {
		s := &huma.Schema{Type: "object", Properties: properties, Required: required}
		if strict {
			s.AdditionalProperties = false
		}
		return s
	}
	switch id {
	case "createCoreCatalogEntry":
		repo := *repository
		repo.Nullable = true
		entry := base(map[string]*huma.Schema{
			"name": {Type: "string", MinLength: new(1), MaxLength: new(64), Pattern: `\S`}, "adapter": {Type: "string", Enum: []any{"xray", "singbox", "mieru", "mtproto"}},
			"source": {Type: "string", Enum: []any{"github", "custom"}}, "repository": &repo,
		}, []string{"name", "adapter", "source"}, true)
		entry.OneOf = []*huma.Schema{
			{Required: []string{"repository"}, Properties: map[string]*huma.Schema{"source": {Type: "string", Enum: []any{"github"}}, "repository": repository}},
			{Properties: map[string]*huma.Schema{"source": {Type: "string", Enum: []any{"custom"}}, "repository": {Type: "null"}}},
		}
		return entry
	case "setManagedCoreSource":
		return base(map[string]*huma.Schema{"repository": repository, "enabled": {Type: "boolean"}, "prereleases": {Type: "boolean"}, "intervalHours": interval, "arches": arches}, []string{"repository", "enabled", "prereleases", "intervalHours", "arches"}, false)
	case "recommendManagedCore":
		return base(map[string]*huma.Schema{"version": version}, []string{"version"}, false)
	case "setManagedCoreVisibility":
		return base(map[string]*huma.Schema{"version": version, "visibility": visibility}, []string{"version", "visibility"}, false)
	case "saveManagedCoreLink":
		return base(map[string]*huma.Schema{"version": version, "arch": arch, "url": stringField(2048), "sha256": {Type: "string", Pattern: `^[a-f0-9]{64}$`}, "visibility": visibility}, []string{"version", "arch", "url", "sha256", "visibility"}, true)
	case "setHysteriaSource":
		return base(map[string]*huma.Schema{"repository": repository, "enabled": {Type: "boolean"}, "prereleases": {Type: "boolean"}, "autoPublish": {Type: "boolean"}, "intervalHours": interval}, []string{"repository", "enabled", "prereleases", "autoPublish", "intervalHours"}, false)
	case "recommendHysteriaCore":
		return base(map[string]*huma.Schema{"label": {Type: "string", Pattern: `^[a-zA-Z0-9][a-zA-Z0-9.+_-]{0,63}$`}}, []string{"label"}, false)
	case "saveHysteriaDraft":
		file := base(map[string]*huma.Schema{"arch": arch, "file": {Type: "string", MaxLength: new(128), Pattern: `^[a-zA-Z0-9][a-zA-Z0-9_.+-]{0,127}$`}, "sha256": {Type: "string", Pattern: `^[a-f0-9]{64}$`}, "url": stringField(2048)}, []string{"arch", "file", "sha256"}, false)
		draft := base(map[string]*huma.Schema{"id": {Type: "string", Format: "uuid"}, "revision": {Type: "integer", Minimum: new(1.0), Maximum: new(2147483647.0)}, "label": {Type: "string", Pattern: `^[a-zA-Z0-9][a-zA-Z0-9.+_-]{0,63}$`}, "version": {Type: "string", MaxLength: new(64), Pattern: hyVersion.String()}, "files": {Type: "array", MaxItems: new(3), Items: file}, "publish": {Type: "boolean"}}, []string{"label", "version", "files", "publish"}, false)
		draft.DependentRequired = map[string][]string{"id": {"revision"}}
		return draft
	case "publishHysteriaCore":
		return base(map[string]*huma.Schema{"revision": {Type: "integer"}}, []string{"revision"}, false)
	case "registerCoreDownload":
		downloadVisibility := &huma.Schema{Type: "string", Enum: []any{"always", "auto", "hidden"}, Default: "always"}
		byTag := base(map[string]*huma.Schema{"tag": {Type: "string", MinLength: new(1), MaxLength: new(80)}, "arches": arches, "visibility": visibility}, []string{"tag", "arches", "visibility"}, false)
		byURL := base(map[string]*huma.Schema{"releaseUrl": {Type: "string", MinLength: new(1), MaxLength: new(2048)}, "arches": arches, "visibility": downloadVisibility}, []string{"releaseUrl"}, false)
		byTag.Not = &huma.Schema{Required: []string{"releaseUrl"}}
		byURL.Not = &huma.Schema{Required: []string{"tag"}}
		return &huma.Schema{OneOf: []*huma.Schema{byTag, byURL}}
	case "retryCoreDownload":
		return base(map[string]*huma.Schema{"version": version, "arch": arch}, []string{"version", "arch"}, false)
	default:
		return base(nil, nil, false)
	}
}

// RegisterWrites requires the authenticated role=admin group and the standard JSON parser.
func RegisterWrites(admin huma.API, s *Store) {
	registerImports(admin, s)
	op := registerWriteOps("POST", base, "createCoreCatalogEntry")
	op.DefaultStatus = 201
	op.Parameters = []*huma.Param{httpjson.StringParam("lang", false)}
	huma.Register(admin, op, func(ctx context.Context, in *rootWrite) (*writeEntryOutput, error) {
		l, e := locale(in.lang)
		if e != nil {
			return nil, answer(e)
		}
		v, e := body(ctx, false)
		if e != nil {
			return nil, e
		}
		out, e := s.CreateEntry(ctx, v, l)
		if e != nil {
			return nil, answer(e)
		}
		return &writeEntryOutput{Body: out}, nil
	})
	documentCoreReleaseWrite(admin, op)
	for _, r := range []struct{ m, k, id string }{{"PUT", "recommendation", "recommendManagedCore"}, {"PUT", "source", "setManagedCoreSource"}, {"PUT", "visibility", "setManagedCoreVisibility"}, {"POST", "custom", "saveManagedCoreLink"}} {
		op := registerWriteOps(r.m, base+"/{catalogId}/"+r.k, r.id)
		huma.Register(admin, op, func(ctx context.Context, in *catalogInput) (*objOutput, error) {
			if r.k != "custom" && !validID(in.CatalogID) {
				return nil, answer(invalid("catalogId"))
			}
			v, e := body(ctx, r.k == "custom")
			if e != nil {
				return nil, e
			}
			out, e := s.EditManaged(ctx, in.CatalogID, r.k, v)
			if e != nil {
				return nil, answer(e)
			}
			return &objOutput{Body: out}, nil
		})
		documentCoreReleaseWrite(admin, op)
	}
	for _, r := range []struct{ m, k, id string }{{"PUT", "recommendation", "recommendHysteriaCore"}, {"PUT", "source", "setHysteriaSource"}, {"POST", "custom", "saveHysteriaDraft"}} {
		op := registerWriteOps(r.m, base+"/hysteria/"+r.k, r.id)
		huma.Register(admin, op, func(ctx context.Context, _ *emptyInput) (*objOutput, error) {
			v, e := body(ctx, r.k == "custom")
			if e != nil {
				return nil, e
			}
			out, e := s.EditHysteria(ctx, r.k, "", v)
			if e != nil {
				return nil, answer(e)
			}
			return &objOutput{Body: out}, nil
		})
		documentCoreReleaseWrite(admin, op)
	}
	op = registerWriteOps("POST", base+"/hysteria/{id}/publish", "publishHysteriaCore")
	huma.Register(admin, op, func(ctx context.Context, in *pubInput) (*objOutput, error) {
		if _, bad := httpjson.ParseUUID("id", in.ID); bad != nil {
			return nil, answer(invalid("id"))
		}
		v, e := body(ctx, false)
		if e != nil {
			return nil, e
		}
		out, e := s.EditHysteria(ctx, "publish", in.ID, v)
		if e != nil {
			return nil, answer(e)
		}
		return &objOutput{Body: out}, nil
	})
	documentCoreReleaseWrite(admin, op)
}
