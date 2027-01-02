package corereleases

import (
	"context"
	"errors"
	"github.com/danielgtaylor/huma/v2"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/corereleases/sqlcgen"
)

func registerUpstream(admin huma.API, s *Store) {
	huma.Register(admin, operation("GET", base+"/{catalogId}/upstream", "listCoreUpstream"), func(ctx context.Context, in *catalogInput) (*objOutput, error) {
		if !validID(in.CatalogID) {
			return nil, answer(invalid("catalogId"))
		}
		v, e := s.Upstream(ctx, in.CatalogID)
		if e != nil {
			return nil, answer(e)
		}
		return &objOutput{Body: v}, nil
	})
}
func registerImports(admin huma.API, s *Store) {
	for _, route := range []struct{ k, id string }{{"download", "registerCoreDownload"}, {"retry", "retryCoreDownload"}, {"scan", "scanManagedCores"}} {
		op := operation("POST", base+"/{catalogId}/"+route.k, route.id)
		if route.k != "scan" {
			op = registerWriteOps("POST", base+"/{catalogId}/"+route.k, route.id)
		}
		huma.Register(admin, op, func(ctx context.Context, in *catalogInput) (*objOutput, error) {
			if !validID(in.CatalogID) {
				return nil, answer(invalid("catalogId"))
			}
			var out obj
			var e error
			if route.k == "scan" {
				e = s.ScanManaged(ctx, in.CatalogID, true)
				if e == nil {
					out, e = s.Managed(ctx, in.CatalogID, "", false, false)
				}
			} else {
				b, err := body(ctx, false)
				if err != nil {
					return nil, err
				}
				if route.k == "download" {
					out, e = s.Download(ctx, in.CatalogID, b)
				} else {
					out, e = s.Retry(ctx, in.CatalogID, b)
				}
			}
			if e != nil {
				return nil, answer(e)
			}
			return &objOutput{Body: out}, nil
		})
		if route.k != "scan" {
			documentCoreReleaseWrite(admin, op)
		}
	}
	huma.Register(admin, operation("POST", base+"/hysteria/scan", "scanHysteriaCores"), func(ctx context.Context, _ *emptyInput) (*objOutput, error) {
		if e := s.ScanHysteria(ctx, true); e != nil {
			return nil, answer(e)
		}
		return &objOutput{Body: obj{"ok": true}}, nil
	})
}

// ScanDue applies each source's own schedule. A failed source does not suppress
// another. All network reads occur outside SQL transactions.
func (s *Store) ScanDue(ctx context.Context) error {
	var failures []error
	if e := s.ScanHysteria(ctx, false); e != nil {
		failures = append(failures, e)
	}
	if e := s.scanDueManaged(ctx); e != nil {
		failures = append(failures, e)
	}
	return errors.Join(failures...)
}

// ScanDueManaged refreshes only operator-managed catalogs (the Xray branch of
// the Fastify importer). Hysteria has its own source and schedule.
func (s *Store) ScanDueManaged(ctx context.Context) error {
	return s.scanDueManaged(ctx)
}

func (s *Store) scanDueManaged(ctx context.Context) error {
	var failures []error
	ids, e := sqlcgen.New(s.db).DueManagedCatalogs(ctx)
	if e != nil {
		return errors.Join(append(failures, errors.New("read managed scan schedule failed"))...)
	}
	for _, id := range ids {
		if e = s.ScanManaged(ctx, id, false); e != nil {
			failures = append(failures, e)
		}
	}
	return errors.Join(failures...)
}
