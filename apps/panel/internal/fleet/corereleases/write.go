package corereleases

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/corereleases/sqlcgen"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/nodecreate"
	"slices"
	"strings"
)

func (s *Store) CreateEntry(ctx context.Context, body any, lang string) (inventoryRow, error) {
	e, nameKey, err := entryInput(body)
	if err != nil {
		return inventoryRow{}, err
	}
	id, err := sqlcgen.New(s.db).CreateCatalogEntry(ctx, sqlcgen.CreateCatalogEntryParams{Name: e.Name, NameKey: nameKey, Adapter: e.Adapter, Source: e.Source, Repository: e.Repository})
	if missing(err) {
		return inventoryRow{}, deny(409, "CATALOG_NAME_EXISTS")
	}
	if err != nil {
		return inventoryRow{}, errors.New("create catalog failed")
	}
	e.ID = id.String()
	return entryRow(lang, e, policySummary{}, 0)
}
func lockManaged(ctx context.Context, q *sqlcgen.Queries, e entry) error {
	p := defaults(e)
	if err := q.InitManagedPolicy(ctx, sqlcgen.InitManagedPolicyParams{CatalogID: e.ID, Repository: p.Repository, Arches: p.Arches, Recommended: p.Recommended}); err != nil {
		return errors.New("initialize core policy failed")
	}
	if _, err := q.LockManagedPolicy(ctx, e.ID); err != nil {
		return errors.New("lock core policy failed")
	}
	return nil
}
func (s *Store) EditManaged(ctx context.Context, id, action string, body any) (obj, error) {
	err := s.write(ctx, func(q *sqlcgen.Queries) error {
		entry, e := lookup(ctx, q, id)
		if e != nil {
			return e
		}
		if action == "custom" && entry.Source != "custom" {
			return deny(409, "NOT_FILE_SOURCE")
		}
		f := parseFields(body)
		switch action {
		case "source":
			repo := f.repo("repository")
			enable := f.b("enabled")
			pre := f.b("prereleases")
			hours := f.interval()
			a, ok := f.m["arches"].([]any)
			if !ok || len(a) < 1 || len(a) > len(arches) {
				f.fail("arches")
			}
			as := []string{}
			for i, v := range a {
				x, _ := v.(string)
				if !supportedArch(x) {
					f.fail(fmt.Sprintf("arches.%d", i))
				}
				if slices.Contains(as, x) {
					f.fail("arches")
				}
				as = append(as, x)
			}
			if f.err != nil {
				return f.err
			}
			if entry.Source != "github" {
				return deny(409, "NO_GITHUB_SOURCE")
			}
			for _, x := range as {
				if !slices.Contains(supported(entry.Adapter), x) {
					return deny(400, "INVALID_ARCH")
				}
			}
			if err := lockManaged(ctx, q, entry); err != nil {
				return err
			}
			n, err := q.SetManagedSource(ctx, sqlcgen.SetManagedSourceParams{ID: entry.ID, Repo: &repo, Enabled: enable, Prereleases: pre, Hours: hours, Arches: as})
			if err != nil {
				return errors.New("update core source failed")
			}
			if n != 1 {
				return deny(409, "SCAN_RUNNING")
			}
			return nil
		case "visibility", "recommendation":
			v := f.str("version", validateVersion)
			vis := ""
			if action == "visibility" {
				vis = f.str("visibility", visibility)
			}
			if f.err != nil {
				return f.err
			}
			if err := lockManaged(ctx, q, entry); err != nil {
				return err
			}
			st, err := stateOf(ctx, q, entry)
			if err != nil {
				return err
			}
			if action == "recommendation" {
				if !slices.ContainsFunc(st.picks(""), func(p pick) bool { return p.Version == v }) {
					return deny(409, "RELEASE_UNAVAILABLE")
				}
				if err = q.SetManagedRecommendation(ctx, sqlcgen.SetManagedRecommendationParams{CatalogID: entry.ID, Recommended: &v}); err != nil {
					return errors.New("update recommended core failed")
				}
				return nil
			}
			for _, row := range st.Versions {
				if row.Version != v {
					continue
				}
				if vis == "hidden" && st.Policy.Recommended != nil && *st.Policy.Recommended == v {
					return deny(409, "DEFAULT_CANNOT_BE_HIDDEN")
				}
				if vis != "hidden" && (!row.Compatible || !slices.ContainsFunc(row.Assets, func(a mAsset) bool { return a.Verified })) {
					return deny(409, "RELEASE_UNAVAILABLE")
				}
				if err := q.SetManagedVisibility(ctx, sqlcgen.SetManagedVisibilityParams{CatalogID: entry.ID, Version: v, Origin: row.Origin, Tag: row.Tag, Repository: row.Repository, Visibility: vis}); err != nil {
					return errors.New("update visibility failed")
				}
				return nil
			}
			return deny(404, "RELEASE_NOT_FOUND")
		case "custom":
			v := f.str("version", func(s string) bool { return len(s) <= 64 && hyVersion.MatchString(s) })
			arch := f.str("arch", supportedArch)
			supplied := f.str("url", shortText)
			digest := f.str("sha256", digestRE.MatchString)
			vis := f.str("visibility", visibility)
			f.strict("version", "arch", "url", "sha256", "visibility")
			if f.err != nil {
				return f.err
			}
			if !allowed(entry.Adapter, v) {
				return deny(409, "VERSION_BLOCKED")
			}
			if !slices.Contains(supported(entry.Adapter), arch) {
				return deny(400, "INVALID_ARCH")
			}
			u := nodecreate.ArtifactURL("", "", "", supplied)
			if u == "" {
				return deny(400, "ARTIFACT_URL_INVALID")
			}
			file := u[strings.LastIndex(u, "/")+1:]
			if entry.Adapter == "mieru" && !strings.HasSuffix(file, ".deb") || entry.Adapter == "mtproto" && !strings.HasSuffix(file, ".tar.gz") {
				return deny(400, "ARTIFACT_URL_INVALID")
			}
			if err := lockManaged(ctx, q, entry); err != nil {
				return err
			}
			st, err := stateOf(ctx, q, entry)
			if err != nil {
				return err
			}
			a := []mAsset{}
			for _, old := range st.Versions {
				if old.Version == v {
					if old.Origin != "custom" {
						return deny(409, "VERSION_EXISTS")
					}
					a = old.Assets
					break
				}
			}
			item := mAsset{Arch: arch, File: file, URL: u, SHA: &digest, Verified: true}
			i := slices.IndexFunc(a, func(q mAsset) bool { return q.Arch == arch })
			if i >= 0 {
				if a[i].SHA != nil && *a[i].SHA != digest {
					return deny(409, "IMMUTABLE_ARTIFACT")
				}
				a[i] = item
			} else {
				a = append(a, item)
			}
			b, err := json.Marshal(a)
			if err != nil {
				return errors.New("encode custom assets failed")
			}
			if err = q.SaveCustomManagedVersion(ctx, sqlcgen.SaveCustomManagedVersionParams{CatalogID: entry.ID, Version: v, Tag: "v" + v, Visibility: vis, Assets: b}); err != nil {
				return errors.New("save custom assets failed")
			}
			return nil
		default:
			return errors.New("unsupported operator operation")
		}
	})
	if err != nil {
		return nil, err
	}
	return s.Managed(ctx, id, "", false, false)
}
func (s *Store) EditHysteria(ctx context.Context, action, id string, body any) (obj, error) {
	f := parseFields(body)
	var result = obj{"ok": true}
	e := s.write(ctx, func(q *sqlcgen.Queries) error {
		switch action {
		case "source":
			repo := f.repo("repository")
			enabled := f.b("enabled")
			pre := f.b("prereleases")
			pub := f.b("autoPublish")
			hrs := f.interval()
			if f.err != nil {
				return f.err
			}
			if err := q.InitHysteria(ctx); err != nil {
				return errors.New("initialize source failed")
			}
			n, err := q.SetHysteriaSource(ctx, sqlcgen.SetHysteriaSourceParams{Repo: repo, Enabled: enabled, Prereleases: pre, Publish: pub, Hours: hrs})
			if err != nil {
				return errors.New("update source failed")
			}
			if n == 0 {
				return deny(409, "SCAN_RUNNING")
			}
			return nil
		case "recommendation":
			lab := f.str("label", labelRE.MatchString)
			if f.err != nil {
				return f.err
			}
			if !slices.ContainsFunc(static.Manifest["hysteria"].Releases, func(v release) bool { return v.Version == lab }) {
				rows, e := q.HysteriaReleases(ctx)
				if e != nil {
					return errors.New("read Hysteria rows failed")
				}
				good := false
				for _, r := range rows {
					if r.Label == lab && r.Published && allowed("hysteria", r.Version) {
						a, e := hyAssets(r)
						if e != nil {
							return e
						}
						good = ready(r, a)
						break
					}
				}
				if !good {
					return deny(409, "RELEASE_UNAVAILABLE")
				}
			}
			if err := q.InitHysteria(ctx); err != nil {
				return errors.New("initialize source failed")
			}
			if err := q.SetHysteriaRecommendation(ctx, &lab); err != nil {
				return errors.New("update recommendation failed")
			}
			return nil
		case "publish":
			uid, err := uuid.Parse(id)
			if err != nil {
				return invalid("id")
			}
			revision := f.number("revision", -2147483648, 2147483647)
			if f.err != nil {
				return f.err
			}
			locked, err := q.LockHyRelease(ctx, uid)
			if missing(err) {
				return deny(400, "RELEASE_NOT_READY")
			}
			if err != nil {
				return errors.New("lock release failed")
			}
			r := sqlcgen.HysteriaReleasesRow(locked)
			a, err := hyAssets(r)
			if err != nil {
				return err
			}
			if r.Issue != nil || !ready(r, a) || !allowed("hysteria", r.Version) {
				return deny(400, "RELEASE_NOT_READY")
			}
			n, err := q.PublishHysteria(ctx, sqlcgen.PublishHysteriaParams{ID: uid, Revision: int32(revision)})
			if err != nil {
				return errors.New("publish Hysteria failed")
			}
			if n == 0 {
				return deny(409, "DRAFT_CHANGED")
			}
			return nil
		case "custom":
			saved, err := saveHysteriaDraft(ctx, q, f)
			if err != nil {
				return err
			}
			result = obj{"id": saved.String()}
			return nil
		default:
			return errors.New("unsupported operator operation")
		}
	})
	if e != nil {
		return nil, e
	}
	return result, nil
}
