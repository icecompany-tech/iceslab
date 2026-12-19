package corereleases

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/corereleases/sqlcgen"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/nodecreate"
	"regexp"
	"slices"
	"strings"
)

var hyVersion = regexp.MustCompile(`^[0-9]+\.[0-9]+\.[0-9]+(?:[-+][0-9A-Za-z.-]+)?$`)

type fileInput struct{ arch, file, sha, url string }

func saveHysteriaDraft(ctx context.Context, q *sqlcgen.Queries, f fields) (uuid.UUID, error) {
	fail := func(e error) (uuid.UUID, error) { return uuid.Nil, e }
	var id uuid.UUID
	var revision int
	if _, ok := f.m["id"]; ok {
		id, _ = uuid.Parse(f.str("id", func(s string) bool { return ordinal(s) && validID(s) }))
	}
	if _, ok := f.m["revision"]; ok {
		revision = f.number("revision", 1, 2147483647)
	}
	label := f.str("label", labelRE.MatchString)
	version := f.str("version", func(v string) bool { return len(v) <= 64 && hyVersion.MatchString(v) })
	fs, ok := f.m["files"].([]any)
	if !ok || len(fs) > 3 {
		f.fail("files")
	}
	var files []fileInput
	for i, v := range fs {
		z := parseFields(v)
		a := fileInput{arch: z.str("arch", supportedArch), file: z.str("file", fileRE.MatchString), sha: z.str("sha256", digestRE.MatchString)}
		if _, ok := z.m["url"]; ok {
			a.url = z.str("url", shortText)
		}
		if z.err != nil {
			var x *failure
			if errors.As(z.err, &x) && x.field != nil {
				p := fmt.Sprintf("files.%d", i)
				if *x.field != "" {
					p += "." + *x.field
				}
				f.fail(p)
			}
		}
		files = append(files, a)
	}
	publish := f.b("publish")
	if f.err != nil {
		return fail(f.err)
	}
	if slices.ContainsFunc(static.Manifest["hysteria"].Releases, func(v release) bool { return v.Version == label }) {
		return fail(deny(409, "LABEL_EXISTS"))
	}
	seen := map[string]bool{}
	for _, a := range files {
		if seen[a.arch] {
			return fail(deny(400, "DUPLICATE_ARCH"))
		}
		seen[a.arch] = true
	}
	var previous []obj
	var repair bool
	if _, present := f.m["id"]; present {
		r, e := q.LockHyRelease(ctx, id)
		if missing(e) {
			return fail(deny(409, "DRAFT_CHANGED"))
		}
		if e != nil {
			return fail(errors.New("read Hysteria draft failed"))
		}
		previous, e = hyAssets(sqlcgen.HysteriaReleasesRow(r))
		if e != nil {
			return fail(e)
		}
		repair = r.Published && slices.ContainsFunc(previous, func(v obj) bool { return v["url"] == nil })
		if r.Origin != "custom" || (r.Published && !repair) || int(r.Revision) != revision {
			return fail(deny(409, "DRAFT_CHANGED"))
		}
		if repair && (r.Label != label || r.Version != version || len(previous) != len(files) || slices.ContainsFunc(previous, func(a obj) bool {
			return !slices.ContainsFunc(files, func(i fileInput) bool { return i.arch == a["arch"] && i.sha == a["sha256"] })
		})) {
			return fail(deny(409, "ARTIFACT_IDENTITY_CHANGED"))
		}
	}
	manifest := []obj{}
	for _, a := range files {
		url := ""
		if a.url != "" {
			url = nodecreate.ArtifactURL("", "", "", a.url)
		} else {
			for _, p := range previous {
				if p["arch"] == a.arch && p["file"] == a.file && p["sha256"] == a.sha {
					url, _ = p["url"].(string)
				}
			}
		}
		if url == "" || !strings.HasSuffix(url, "/"+a.file) {
			return fail(deny(400, "ARTIFACT_URL_INVALID"))
		}
		manifest = append(manifest, obj{"arch": a.arch, "file": a.file, "sha256": a.sha, "url": url, "verified": true})
	}
	publish = publish || repair
	var issue *string
	if len(manifest) == 0 {
		issue = new("NO_FILES")
	} else if !allowed("hysteria", version) {
		issue = new("VERSION_BLOCKED")
	}
	if publish && issue != nil {
		return fail(deny(400, "RELEASE_NOT_READY"))
	}
	data, e := json.Marshal(manifest)
	if e != nil {
		return fail(errors.New("encode Hysteria draft failed"))
	}
	if _, present := f.m["id"]; present {
		n, e := q.SaveHysteriaDraft(ctx, sqlcgen.SaveHysteriaDraftParams{ID: id, Revision: int32(revision), Label: label, Version: version, Manifest: data, Published: publish, Issue: issue})
		if labelClash(e) {
			return fail(deny(409, "LABEL_EXISTS"))
		}
		if e != nil {
			return fail(errors.New("update Hysteria draft failed"))
		}
		if n != 1 {
			return fail(deny(409, "DRAFT_CHANGED"))
		}
		return id, nil
	}
	saved, e := q.InsertHysteriaDraft(ctx, sqlcgen.InsertHysteriaDraftParams{Label: label, Version: version, Published: publish, Issue: issue, Manifest: data})
	if labelClash(e) {
		return fail(deny(409, "LABEL_EXISTS"))
	}
	if e != nil {
		return fail(errors.New("insert Hysteria draft failed"))
	}
	return saved, nil
}
