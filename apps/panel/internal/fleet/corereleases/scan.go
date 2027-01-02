package corereleases

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/corereleases/sqlcgen"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/nodecreate"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/httpjson"
	"slices"
	"sort"
	"strings"
	"time"
)

func runAsset(a mAsset) obj {
	v := obj{"arch": a.Arch, "file": a.File, "verified": a.Verified, "issue": a.Issue}
	if a.URL != "" {
		v["url"] = a.URL
	}
	return v
}
func (s *Store) Retry(ctx context.Context, id string, input any) (obj, error) {
	f := parseFields(input)
	v := f.str("version", validateVersion)
	arch := f.str("arch", supportedArch)
	if f.err != nil {
		return nil, f.err
	}
	q := sqlcgen.New(s.db)
	en, e := lookup(ctx, q, id)
	if e != nil {
		return nil, e
	}
	st, e := stateOf(ctx, q, en)
	if e != nil {
		return nil, e
	}
	i := slices.IndexFunc(st.Versions, func(r mVersion) bool { return r.Version == v })
	if i < 0 {
		return nil, deny(409, "RELEASE_UNAVAILABLE")
	}
	r := st.Versions[i]
	if r.Repository == nil || r.Origin == "builtin" || r.Origin == "custom" {
		return nil, deny(409, "RELEASE_UNAVAILABLE")
	}
	src, e := s.resolveSource(ctx, id)
	if e != nil {
		return nil, e
	}
	if !slices.Contains(supported(src.adapter), arch) {
		return nil, deny(400, "INVALID_ARCH")
	}
	if !strings.EqualFold(src.repo, *r.Repository) {
		return nil, deny(409, "SOURCE_CHANGED")
	}
	ctx, stop := context.WithTimeout(ctx, 4*time.Minute)
	defer stop()
	row, e := s.release(ctx, src, r.Tag)
	if e != nil {
		return nil, e
	}
	origin := "manual"
	if r.Origin == "auto" {
		origin = "auto"
	}
	pref := ""
	for _, a := range r.Assets {
		if a.Arch == arch {
			pref = a.File
		}
	}
	res, e := s.register(ctx, id, src, row, []string{arch}, origin, "", "", pref)
	if e != nil {
		return nil, e
	}
	e = s.write(ctx, func(q *sqlcgen.Queries) error {
		if e := lockManaged(ctx, q, en); e != nil {
			return e
		}
		p, e := q.ManagedPolicy(ctx, id)
		if e != nil {
			return errors.New("read last run failed")
		}
		if len(res.Assets) == 0 || len(p.LastRun) == 0 {
			return nil
		}
		run, e := projectRun(p.LastRun)
		if e != nil || run == nil {
			return nil
		}
		for _, rr := range run.Releases {
			if rr.Version != v {
				continue
			}
			for j, a := range rr.Assets {
				if a["arch"] == arch {
					rr.Assets[j] = runAsset(res.Assets[0])
					b, e := json.Marshal(run)
					if e != nil {
						return errors.New("encode retry receipt failed")
					}
					if e = q.UpdateManagedRun(ctx, sqlcgen.UpdateManagedRunParams{CatalogID: id, LastRun: b}); e != nil {
						return errors.New("write retry receipt failed")
					}
					return nil
				}
			}
		}
		return nil
	})
	if e != nil {
		return nil, e
	}
	return s.Managed(ctx, id, "", false, false)
}
func (s *Store) ScanManaged(ctx context.Context, id string, force bool) (err error) {
	lease := uuid.NewString()
	var sel []string
	var skipped bool
	err = s.write(ctx, func(q *sqlcgen.Queries) error {
		en, e := lookup(ctx, q, id)
		if e != nil {
			return e
		}
		if e = lockManaged(ctx, q, en); e != nil {
			return e
		}
		p, e := q.ManagedPolicy(ctx, id)
		if e != nil {
			return errors.New("read scan policy failed")
		}
		if !force && (!p.Enabled || p.CheckedAt != nil && time.Since(*p.CheckedAt) < time.Duration(p.IntervalHours)*time.Hour) {
			skipped = true
			return nil
		}
		n, e := q.StartManagedScan(ctx, sqlcgen.StartManagedScanParams{CatalogID: id, ScanID: &lease})
		if e != nil {
			return errors.New("claim scan failed")
		}
		if n == 0 {
			if force {
				return deny(409, "SCAN_RUNNING")
			}
			skipped = true
			return nil
		}
		sel = p.Arches
		return nil
	})
	if err != nil || skipped {
		return err
	}
	results := []obj{}
	q := sqlcgen.New(s.db)
	defer func() {
		c, end := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer end()
		var code *string
		if err != nil {
			v := "IMPORT_FAILED"
			var f *failure
			if errors.As(err, &f) {
				v = f.code
			}
			code = &v
		}
		b, e := json.Marshal(obj{"at": httpjson.ISO(time.Now()), "releases": results})
		if e == nil {
			e = q.FinishManagedScan(c, sqlcgen.FinishManagedScanParams{CatalogID: id, ScanID: &lease, LastRun: b, LastError: code})
		}
		if err == nil && e != nil {
			err = errors.New("record scan result failed")
		}
	}()
	c, end := context.WithTimeout(ctx, 4*time.Minute)
	defer end()
	src, e := s.resolveSource(c, id)
	if e != nil {
		return e
	}
	list, e := s.items(c, src)
	if e != nil {
		return e
	}
	list = slices.DeleteFunc(list, func(r releaseRow) bool { return !allowed(src.adapter, src.version(r.Tag)) })
	sort.SliceStable(list, func(i, j int) bool {
		n, ok := nodecreate.CompareReleaseVersions(src.version(list[i].Tag), src.version(list[j].Tag))
		if ok {
			return n > 0
		}
		return list[i].Tag > list[j].Tag
	})
	en, e := lookup(c, q, id)
	if e != nil {
		return e
	}
	st, e := stateOf(c, q, en)
	if e != nil {
		return e
	}
	existing := map[string]mVersion{}
	for _, r := range st.Versions {
		existing[r.Version] = r
	}
	if e = s.write(c, func(q *sqlcgen.Queries) error {
		if e := lockManaged(c, q, en); e != nil {
			return e
		}
		l, e := q.ManagedLeaseInfo(c, id)
		if e != nil || textOr(l.ScanID, "") != lease {
			return deny(409, "SOURCE_CHANGED")
		}
		for _, r := range list {
			v := src.version(r.Tag)
			if _, ok := existing[v]; ok {
				continue
			}
			b, e := json.Marshal(src.files(r, ""))
			if e != nil {
				return errors.New("encode discovery failed")
			}
			if e = q.DiscoverManaged(c, sqlcgen.DiscoverManagedParams{CatalogID: id, Version: v, Tag: r.Tag, Repository: &src.repo, Assets: b}); e != nil {
				return errors.New("record discovery failed")
			}
		}
		return nil
	}); e != nil {
		return e
	}
	type choice struct {
		r  releaseRow
		as []string
	}
	var choices []choice
	for _, arch := range supported(src.adapter) {
		if !slices.Contains(sel, arch) {
			continue
		}
		for _, r := range list {
			v := src.version(r.Tag)
			if cur, ok := existing[v]; ok && (cur.Visibility == "hidden" || cur.Origin == "custom" || !strings.EqualFold(textOr(cur.Repository, ""), src.repo)) {
				continue
			}
			if !slices.ContainsFunc(src.files(r, ""), func(a mAsset) bool { return a.Arch == arch }) {
				continue
			}
			i := slices.IndexFunc(choices, func(k choice) bool { return k.r.Tag == r.Tag })
			if i < 0 {
				choices = append(choices, choice{r, []string{arch}})
			} else {
				choices[i].as = append(choices[i].as, arch)
			}
			break
		}
	}
	for _, k := range choices {
		r, e := s.register(c, id, src, k.r, k.as, "auto", "", lease, "")
		if e != nil {
			return e
		}
		a := []obj{}
		for _, v := range r.Assets {
			a = append(a, runAsset(v))
		}
		results = append(results, obj{"version": r.Version, "assets": a})
	}
	return nil
}
