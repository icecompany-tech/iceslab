package corereleases

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/corereleases/sqlcgen"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/nodecreate"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"
)

func (s *Store) ScanHysteria(ctx context.Context, force bool) (err error) {
	q := sqlcgen.New(s.db)
	if e := q.InitHysteria(ctx); e != nil {
		return errors.New("initialize Hysteria source failed")
	}
	src, e := q.HysteriaSources(ctx)
	if e != nil {
		return errors.New("read Hysteria source failed")
	}
	start := time.Now()
	if !force && (!src.Enabled || src.CheckedAt != nil && start.Sub(*src.CheckedAt) < time.Duration(src.IntervalHours)*time.Hour) {
		return nil
	}
	lease := uuid.NewString()
	n, e := q.StartHyScan(ctx, &lease)
	if e != nil {
		return errors.New("claim Hysteria scan failed")
	}
	if n == 0 {
		if force {
			return deny(409, "SCAN_RUNNING")
		}
		return nil
	}
	defer func() {
		c, end := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer end()
		var issue *string
		if err != nil {
			issue = new("IMPORT_FAILED")
		}
		e := q.FinishHyScan(c, sqlcgen.FinishHyScanParams{Issue: issue, Started: start, Lease: &lease})
		if err == nil && e != nil {
			err = errors.New("finish Hysteria scan failed")
		}
	}()
	if !repoRE.MatchString(src.Repository) || len(src.Repository) > 165 {
		return deny(400, "INVALID_RELEASE_SOURCE")
	}
	c, stop := context.WithTimeout(ctx, 4*time.Minute)
	defer stop()
	rows, e := q.HyTracked(c, src.Repository)
	if e != nil {
		return errors.New("read tracked Hysteria releases failed")
	}
	known, pending := map[string]bool{}, map[string]bool{}
	for _, r := range rows {
		p := strings.Split(textOr(r.SourceKey, ""), "/")
		k := p[len(p)-1]
		known[k] = true
		if !r.Published && r.Issue != nil {
			pending[k] = true
		}
	}
	fixVer := func(tag string) string {
		for _, p := range []string{"app/v", "v"} {
			if strings.HasPrefix(tag, p) {
				return strings.TrimPrefix(tag, p)
			}
		}
		return tag
	}
	eligible := func(r releaseRow) bool {
		v := fixVer(r.Tag)
		return !r.Draft && (!r.Prerelease || src.Prereleases) && len(v) <= 64 && hyVersion.MatchString(v)
	}
	save := func(r releaseRow) error {
		return s.write(c, func(q *sqlcgen.Queries) error {
			v := fixVer(r.Tag)
			id := strconv.FormatInt(r.ID, 10)
			key := strings.ToLower(src.Repository) + "/" + id
			old, e := q.HySourceRelease(c, &key)
			found := e == nil
			if e != nil && !missing(e) {
				return errors.New("read Hysteria release failed")
			}
			meta := []mAsset{}
			for _, arch := range arches {
				file := static.Manifest["hysteria"].Releases[0].Assets[arch].File
				i := slices.IndexFunc(r.Assets, func(a struct {
					Name   string  `json:"name"`
					Digest *string `json:"digest"`
				}) bool {
					return a.Name == file
				})
				if i < 0 {
					continue
				}
				u := nodecreate.ArtifactURL(src.Repository, r.Tag, file, "")
				if u == "" {
					return deny(400, "ARTIFACT_URL_INVALID")
				}
				d := strings.TrimPrefix(textOr(r.Assets[i].Digest, ""), "sha256:")
				var sha *string
				if digestRE.MatchString(d) {
					sha = &d
				}
				meta = append(meta, mAsset{Arch: arch, File: file, SHA: sha, URL: u, Verified: sha != nil})
			}
			var prev []mAsset
			if found && json.Unmarshal(old.Manifest, &prev) != nil {
				return storedProblem("Hysteria manifest")
			}
			same := found && old.Version == v && len(prev) == len(meta)
			if same {
				for i, a := range prev {
					if a.File != meta[i].File || !reflect.DeepEqual(a.SHA, meta[i].SHA) {
						same = false
						break
					}
				}
			}
			if found && old.Published {
				var issue *string
				if !same {
					issue = new("UPSTREAM_CHANGED")
				}
				if reflect.DeepEqual(issue, old.Issue) {
					return nil
				}
				n, e := q.HeartbeatHyScan(c, &lease)
				if e != nil || n == 0 {
					return deny(409, "SOURCE_CHANGED")
				}
				if e = q.MarkHyIssue(c, sqlcgen.MarkHyIssueParams{ID: old.ID, Issue: issue}); e != nil {
					return errors.New("record upstream change failed")
				}
				return nil
			}
			if slices.ContainsFunc(static.Manifest["hysteria"].Releases, func(b release) bool { return b.Version == v }) {
				return nil
			}
			var issue *string
			switch {
			case !allowed("hysteria", v):
				issue = new("VERSION_BLOCKED")
			case len(meta) == 0:
				issue = new("NO_FILES")
			case slices.ContainsFunc(meta, func(a mAsset) bool { return a.SHA == nil }):
				issue = new("MISSING_CHECKSUM")
			}
			publish := src.AutoPublish && issue == nil
			if found && same && reflect.DeepEqual(old.Issue, issue) && !publish {
				return nil
			}
			n, e := q.HeartbeatHyScan(c, &lease)
			if e != nil || n == 0 {
				return deny(409, "SOURCE_CHANGED")
			}
			payload := []obj{}
			for _, a := range meta {
				payload = append(payload, obj{"arch": a.Arch, "file": a.File, "sha256": a.SHA, "verified": a.Verified, "url": a.URL})
			}
			b, e := json.Marshal(payload)
			if e != nil {
				return errors.New("encode Hysteria scan failed")
			}
			if found {
				if e = q.RefreshHyRelease(c, sqlcgen.RefreshHyReleaseParams{ID: old.ID, Manifest: b, Issue: issue, Published: publish}); e != nil {
					return errors.New("update Hysteria scan release failed")
				}
				return nil
			}
			if e = q.DiscoverHyRelease(c, sqlcgen.DiscoverHyReleaseParams{Version: v, Fallback: "github-" + id, Key: &key, Tag: &r.Tag, Repo: &src.Repository, Manifest: b, Published: publish, Issue: issue}); e != nil {
				return errors.New("record Hysteria scan release failed")
			}
			return nil
		})
	}
	root := "https://api.github.com/repos/" + src.Repository + "/releases"
	discover := true
	for page := 1; discover; page++ {
		rs, e := s.batch(c, root+"?per_page=30&page="+strconv.Itoa(page), 4<<20)
		if e != nil {
			return e
		}
		for _, r := range rs {
			if !eligible(r) {
				continue
			}
			k := strconv.FormatInt(r.ID, 10)
			delete(pending, k)
			if discover || known[k] {
				if e = save(r); e != nil {
					return e
				}
			}
			if src.CheckedAt == nil || known[k] || slices.ContainsFunc(static.Manifest["hysteria"].Releases, func(v release) bool { return v.Tag == r.Tag }) {
				discover = false
			}
		}
		if len(rs) < 30 {
			break
		}
	}
	for id := range pending {
		if _, e := strconv.ParseUint(id, 10, 64); e != nil {
			continue
		}
		b, e := s.fetch(c, root+"/"+id, 4<<20, "")
		if e != nil {
			continue
		}
		var r releaseRow
		if json.Unmarshal(b, &r) == nil && strconv.FormatInt(r.ID, 10) == id && eligible(r) {
			if e = save(r); e != nil {
				return e
			}
		}
	}
	return nil
}
