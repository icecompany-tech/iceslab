package geosets

import (
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/riverdriver/riverpgxv5"
	"github.com/riverqueue/river/rivertype"
	"log/slog"
	"time"

	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"unicode/utf16"

	"github.com/google/uuid"
	routing "github.com/icecompany-tech/iceslab/apps/panel/internal/routing/contract"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/routing/geosets/sqlcgen"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

func NewDBStore(pool *pgxpool.Pool) *routing.GeoSets { return routing.NewGeoSets(pool) }

type Tx = pgx.Tx
type Writer struct {
	pool *pgxpool.Pool
	h    WriteHooks
}

func NewWriter(pool *pgxpool.Pool, h WriteHooks) *Writer { return &Writer{pool, h} }

type command struct {
	id                           uuid.UUID
	rawID, action, kind, version string
	change                       Change
	file                         Upload
}

func (w *Writer) execute(ctx context.Context, c command) (any, error) {
	tx, e := w.pool.Begin(ctx)
	if e != nil {
		return nil, fmt.Errorf("begin geo edit: %w", e)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	result, e := w.apply(ctx, tx, c)
	if e != nil {
		var pe *pgconn.PgError
		if c.change.Name != nil && errors.As(e, &pe) && pe.Code == "23505" && pe.ConstraintName == "geo_sets_name_key" {
			return nil, nameClash(*c.change.Name)
		}
		return nil, e
	}
	if e = tx.Commit(ctx); e != nil {
		return nil, fmt.Errorf("commit geo edit: %w", e)
	}
	return result, nil
}
func shortFile(s string) string {
	v := utf16.Encode([]rune(s))
	if len(v) > 255 {
		v = v[:255]
	}
	return string(utf16.Decode(v))
}
func (w *Writer) apply(ctx context.Context, tx Tx, c command) (any, error) {
	q := sqlcgen.New(tx)
	id := c.id
	d := c.change
	if c.action == "create" || c.action == "upload" {
		id = uuid.New()
		s := sqlcgen.CreateGeoSourceParams{ID: id, Kind: c.kind, Name: *d.Name}
		if e := checkName(s.Name); e != nil {
			return nil, e
		}
		if c.action == "create" {
			s.SourceType = "url"
			if e := checkURL(*d.URL); e != nil {
				return nil, e
			}
			manual, e := checkedSHA(*d.SHA256Source, d.SHA256)
			if e != nil {
				return nil, e
			}
			s.Url, s.Sha256Source, s.Sha256Manual, s.RefreshHours = d.URL, d.SHA256Source, manual, d.RefreshHours
			if s.RefreshHours == nil {
				v := int32(24)
				s.RefreshHours = &v
			}
		} else {
			s.SourceType = "upload"
			if e := checkUploadSHA(c.file.SHA256); e != nil {
				return nil, e
			}
			fn := shortFile(c.file.Filename)
			s.Filename = &fn
		}
		if e := q.CreateGeoSource(ctx, s); e != nil {
			return nil, fmt.Errorf("create geo set: %w", e)
		}
		if c.action == "create" {
			if e := w.h.Fetch(ctx, tx, id); e != nil {
				return nil, e
			}
		} else if e := Publish(ctx, tx, id, c.kind, s.Name, File{Bytes: c.file.Bytes, ExpectedSHA: c.file.SHA256}); e != nil {
			return nil, e
		}
		return w.h.Project(ctx, tx, id)
	}
	s, e := q.LockedGeoSource(ctx, id)
	if errors.Is(e, pgx.ErrNoRows) {
		return nil, refusal("NOT_FOUND", "geo set "+c.rawID+" not found", nil)
	}
	if e != nil {
		return nil, fmt.Errorf("read geo set: %w", e)
	}
	switch c.action {
	case "replace":
		if s.SourceType != "upload" {
			return nil, invalid("source-not-editable", "only a set that came as an upload takes a new file")
		}
		if e := checkUploadSHA(c.file.SHA256); e != nil {
			return nil, e
		}
		fn := shortFile(c.file.Filename)
		if e = q.UpdateGeoFilename(ctx, sqlcgen.UpdateGeoFilenameParams{ID: id, Filename: &fn}); e != nil {
			break
		}
		e = Publish(ctx, tx, id, s.Kind, s.Name, File{Bytes: c.file.Bytes, ExpectedSHA: c.file.SHA256})
	case "patch":
		if s.SourceType == "builtin" {
			return nil, invalid("source-not-editable", "a built-in set follows the panel's pin and has nothing to edit")
		}
		if s.SourceType != "url" && (d.URL != nil || d.SHA256 != nil || d.SHA256Source != nil || d.RefreshHours != nil) {
			return nil, invalid("source-not-editable", "only a set fetched from a URL has a URL and a sha256 source")
		}
		p := sqlcgen.PatchGeoSourceParams{ID: id, Name: s.Name, Status: s.Status, Url: s.Url, Sha256Source: s.Sha256Source, Sha256Manual: s.Sha256Manual, RefreshHours: s.RefreshHours}
		changed := false
		if d.Name != nil && *d.Name != s.Name {
			if e := checkName(*d.Name); e != nil {
				return nil, e
			}
			clash, e := q.GeoNameTaken(ctx, sqlcgen.GeoNameTakenParams{ID: id, Name: *d.Name})
			if e != nil {
				return nil, fmt.Errorf("check geo name: %w", e)
			}
			if clash {
				return nil, nameClash(*d.Name)
			}
			refs, e := w.h.References(ctx, tx, s.Name)
			if e != nil {
				return nil, e
			}
			if len(refs) > 0 {
				return nil, inUse(fmt.Sprintf("%q cannot be renamed", s.Name), refs)
			}
			p.Name = *d.Name
			changed = true
		}
		if d.URL != nil {
			if e := checkURL(*d.URL); e != nil {
				return nil, e
			}
			p.Url = d.URL
		}
		if d.SHA256 != nil || d.SHA256Source != nil {
			mode := "sidecar"
			if s.Sha256Source != nil {
				mode = *s.Sha256Source
			}
			if d.SHA256Source != nil {
				mode = *d.SHA256Source
			}
			sha, err := checkedSHA(mode, d.SHA256)
			if err != nil {
				return nil, err
			}
			p.Sha256Source = &mode
			p.Sha256Manual = sha
		}
		refresh := d.URL != nil || d.SHA256Source != nil || d.SHA256 != nil
		if refresh {
			p.Status = "checking"
		}
		if d.RefreshHours != nil {
			p.RefreshHours = d.RefreshHours
		}
		if refresh || changed || d.RefreshHours != nil {
			if e = q.PatchGeoSource(ctx, p); e != nil {
				break
			}
		}
		if refresh {
			e = w.h.Fetch(ctx, tx, id)
		}
	case "refresh":
		switch s.SourceType {
		case "builtin":
			pin := BuiltinSHA(s.Kind)
			if s.Sha256 != nil && *s.Sha256 == pin {
				return w.h.Project(ctx, tx, id)
			}
		case "url":
		default:
			return nil, invalid("source-not-editable", "an uploaded set is refreshed by uploading a new file")
		}
		if e = q.CheckingGeoSource(ctx, id); e == nil {
			e = w.h.Fetch(ctx, tx, id)
		}
	case "delete":
		if s.SourceType == "builtin" {
			return nil, refusal("GEO_SET_BUILTIN", fmt.Sprintf("%q is a built-in set and cannot be deleted", s.Name), nil)
		}
		refs, err := w.h.References(ctx, tx, s.Name)
		if err != nil {
			return nil, err
		}
		if len(refs) > 0 {
			return nil, inUse(fmt.Sprintf("%q cannot be deleted", s.Name), refs)
		}
		shas, err := q.GeoVersionHashes(ctx, id)
		if err != nil {
			return nil, fmt.Errorf("read geo hashes: %w", err)
		}
		if e = q.DeleteGeoSource(ctx, id); e == nil {
			e = q.DropUnusedGeoBlobs(ctx, shas)
		}
		if e == nil {
			return nil, nil
		}
	case "rollout":
		if s.CurrentVersionID == nil || s.Version == nil {
			return nil, refusal("GEO_SET_NOT_VERIFIED", fmt.Sprintf("%q has no verified version yet", s.Name), nil)
		}
		if *s.Version != c.version {
			return nil, refusal("GEO_ROLLOUT_STALE", fmt.Sprintf("the plan was for version %s, the set is now at %s: read the plan again", c.version, *s.Version), map[string]any{"current": *s.Version})
		}
		plan, err := w.h.Plan(ctx, tx, id)
		if err != nil {
			return nil, err
		}
		if len(plan.BrokenEntries) > 0 {
			return nil, refusal("GEO_ROLLOUT_BREAKS", "the new version lacks tags that rules name: "+strings.Join(plan.BrokenEntries, ", "), map[string]any{"breaks": plan.Breaks})
		}
		count := 0
		for _, n := range plan.Nodes {
			m, err := w.h.MovePin(ctx, tx, n.ID, id, *s.CurrentVersionID)
			if err != nil {
				return nil, err
			}
			if m || n.Missing {
				if err = w.h.Sync(ctx, tx, n.ID); err != nil {
					return nil, err
				}
				count++
			}
		}
		return map[string]int{"nodes": count}, nil
	default:
		return nil, errors.New("unsupported geo edit")
	}
	if e != nil {
		return nil, fmt.Errorf("apply geo edit: %w", e)
	}
	return w.h.Project(ctx, tx, id)
}

func BuiltinSHA(kind string) string {
	if kind == "geosite" {
		return "ccfd5caee2947964da989f6b94cc3c96f068cba198b163f3ac64def70a0addb5"
	}
	return "1cba1f0982cf62502fa079c66047c3d0c608196da5b3305671e68f60e917a482"
}

// File is verified before publishing. A bad file records a broken attempt and preserves the previous version.
type File struct {
	Bytes                []byte
	Version, ExpectedSHA string
	ETag, LastModified   *string
}

func Publish(ctx context.Context, tx Tx, id uuid.UUID, kind, name string, in File) error {
	q := sqlcgen.New(tx)
	broken := func(s string) error {
		if e := q.BreakGeoSource(ctx, sqlcgen.BreakGeoSourceParams{ID: id, Reason: &s}); e != nil {
			return fmt.Errorf("record geo refusal: %w", e)
		}
		return nil
	}
	if len(in.Bytes) > fileLimit {
		return broken("the file is larger than 64 MB")
	}
	source := sha256.Sum256(in.Bytes)
	sourceSHA := hex.EncodeToString(source[:])
	if in.ExpectedSHA != "" && !strings.EqualFold(sourceSHA, in.ExpectedSHA) {
		return broken(fmt.Sprintf("sha256 of the file is %s, expected %s", sourceSHA, strings.ToLower(in.ExpectedSHA)))
	}
	dat, format, e := toDat(in.Bytes, kind, name)
	if e != nil {
		return broken(e.Error())
	}
	if len(dat) > fileLimit {
		return broken("converted to a .dat the list exceeds the ceiling of 64 MB")
	}
	idx, e := routing.ParseGeoDat(dat, kind)
	if e != nil {
		other := "geoip"
		if kind == "geoip" {
			other = "geosite"
		}
		if _, otherErr := routing.ParseGeoDat(dat, other); otherErr == nil {
			return broken(fmt.Sprintf("this is a %s file, the set is %s", other, kind))
		}
		return broken("not a valid " + kind + " file: " + strings.TrimPrefix(e.Error(), "not a valid geo file: "))
	}
	return publishVerifiedGeo(ctx, q, id, format, sourceSHA, in, dat, idx)
}

func publishVerifiedGeo(ctx context.Context, q *sqlcgen.Queries, id uuid.UUID, format, sourceSHA string, in File, dat []byte, idx *routing.GeoIndex) error {
	tags, e := json.Marshal(idx.TagList())
	if e != nil {
		return fmt.Errorf("encode verified tags: %w", e)
	}
	digest := sha256.Sum256(dat)
	hash := hex.EncodeToString(digest[:])
	label := in.Version
	if label == "" {
		label = sourceSHA[:12]
	}
	if e = q.StoreGeoBlob(ctx, sqlcgen.StoreGeoBlobParams{Sha256: hash, Data: dat, SizeBytes: int32(len(dat))}); e != nil {
		return fmt.Errorf("store verified geo blob: %w", e)
	}
	ver, e := q.StoreGeoVersion(ctx, sqlcgen.StoreGeoVersionParams{ID: uuid.New(), SetID: id, Version: label, Sha256: hash, SizeBytes: int32(len(dat)), Tags: tags, SourceSha256: sourceSHA, Etag: in.ETag, LastModified: in.LastModified})
	if e != nil {
		return fmt.Errorf("store geo version: %w", e)
	}
	if e = q.VerifyGeoSource(ctx, sqlcgen.VerifyGeoSourceParams{ID: id, VersionID: &ver, Format: format}); e != nil {
		return fmt.Errorf("publish geo version: %w", e)
	}
	return nil
}

// Network retrieval is outside all SQL transactions. A locked generation check
// prevents stale content from winning against a source change or deletion.
type fetchStore struct {
	pool         *pgxpool.Pool
	download     func(context.Context, downloadSpec) fetched
	downloadRule func(context.Context, string, string) ruleDownload
	onRuleChange func(context.Context, Tx, uuid.UUID) error
}

func (f *fetchStore) work(ctx context.Context, id uuid.UUID, job *river.Job[fetchJob]) error {
	q := sqlcgen.New(f.pool)
	s, e := q.GeoFetchSnapshot(ctx, id)
	if errors.Is(e, pgx.ErrNoRows) {
		return nil
	}
	if e != nil {
		return fmt.Errorf("read geo fetch source: %w", e)
	}
	spec := downloadSpec{Current: s.CurrentVersionID != nil, ETag: s.Etag, Modified: s.LastModified}
	var rule ruleDownload
	var result fetched
	switch s.SourceType {
	case "rule-url":
		if s.Url == nil || *s.Url == "" {
			return nil
		}
		rule = f.downloadRule(ctx, *s.Url, s.Kind)
	case "url":
		if s.Url == nil {
			return errors.New("geo source URL missing")
		}
		spec.URL = *s.Url
		if s.Sha256Source != nil {
			spec.Mode = *s.Sha256Source
		}
		if s.Sha256Manual != nil {
			spec.Expected = *s.Sha256Manual
		}
	case "builtin":
		spec.Expected = BuiltinSHA(s.Kind)
		if s.Sha256 != nil && *s.Sha256 == spec.Expected {
			return nil
		}
		spec.Version, spec.URL = pinned(s.Kind)
		spec.ETag = nil
		spec.Modified = nil
	default:
		return nil
	}
	if s.SourceType != "rule-url" {
		result = f.download(ctx, spec)
	}
	if ctx.Err() != nil {
		return fmt.Errorf("fetch interrupted: %w", ctx.Err())
	}
	tx, e := f.pool.Begin(ctx)
	if e != nil {
		return fmt.Errorf("begin geo publication: %w", e)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	q = sqlcgen.New(tx)
	if _, e = q.LockedGeoSource(ctx, id); errors.Is(e, pgx.ErrNoRows) {
		return nil
	} else if e != nil {
		return fmt.Errorf("lock geo source: %w", e)
	}
	current, e := q.GeoFetchSnapshot(ctx, id)
	if e != nil {
		return fmt.Errorf("confirm geo source: %w", e)
	}
	if current.RowVersion != s.RowVersion {
		return fmt.Errorf("geo source changed: %w", river.JobSnooze(time.Second))
	}
	switch {
	case s.SourceType == "rule-url":
		var changed bool
		changed, e = storeRuleDownload(ctx, q, id, s.Kind, s.Sha256, rule)
		if e == nil && changed && f.onRuleChange != nil {
			e = f.onRuleChange(ctx, tx, id)
		}
	case result.NotModified:
		e = q.RefreshUnchangedGeo(ctx, id)
	case result.Broken != "":
		e = q.BreakGeoSource(ctx, sqlcgen.BreakGeoSourceParams{ID: id, Reason: &result.Broken})
	default:
		e = Publish(ctx, tx, id, s.Kind, s.Name, result.File)
		if e == nil && s.SourceType == "builtin" {
			now, err := q.LockedGeoSource(ctx, id)
			if err != nil {
				return fmt.Errorf("check built-in geo version: %w", err)
			}
			if now.Status == "verified" {
				e = q.SetGeoBuiltinTag(ctx, sqlcgen.SetGeoBuiltinTagParams{ID: id, Tag: &spec.Version})
			}
		}
	}
	if e != nil {
		return fmt.Errorf("record geo fetch outcome: %w", e)
	}
	if job != nil {
		if _, e = river.JobCompleteTx[*riverpgxv5.Driver](ctx, tx, job); e != nil {
			return fmt.Errorf("finish geo fetch: %w", e)
		}
	}
	if e = tx.Commit(ctx); e != nil {
		return fmt.Errorf("commit geo fetch: %w", e)
	}
	return nil
}

func storeRuleDownload(ctx context.Context, q *sqlcgen.Queries, id uuid.UUID, kind string, priorSHA *string, rule ruleDownload) (bool, error) {
	var changed bool
	if rule.broken == "" {
		idx, err := routing.ParseGeoDat(rule.dat, kind)
		if err != nil {
			return false, fmt.Errorf("validate compiled rule list: %w", err)
		}
		digest := sha256.Sum256(rule.dat)
		hash := hex.EncodeToString(digest[:])
		if err := publishVerifiedGeo(ctx, q, id, "dat", hash, File{}, rule.dat, idx); err != nil {
			return false, err
		}
		changed = priorSHA == nil || *priorSHA != hash
	} else {
		if err := q.BreakGeoSource(ctx, sqlcgen.BreakGeoSourceParams{ID: id, Reason: &rule.broken}); err != nil {
			return false, fmt.Errorf("record rule list failure: %w", err)
		}
	}
	if err := q.RecordRuleRefresh(ctx, sqlcgen.RecordRuleRefreshParams{ID: id, Entries: rule.entries}); err != nil {
		return changed, fmt.Errorf("record rule refresh: %w", err)
	}
	return changed, nil
}
func geoProducer(pool *pgxpool.Pool) (*river.Client[pgx.Tx], error) {
	client, e := river.NewClient(riverpgxv5.New(pool), &river.Config{Schema: "panel"})
	if e != nil {
		return nil, fmt.Errorf("initialize geo queue: %w", e)
	}
	return client, nil
}
func enqueueIfNew(ctx context.Context, client *river.Client[pgx.Tx], tx Tx, id uuid.UUID) (bool, error) {
	result, e := client.InsertTx(ctx, tx, fetchJob{SetID: id}, &river.InsertOpts{Queue: geoQueue, MaxAttempts: 3, UniqueOpts: river.UniqueOpts{ByArgs: true, ByState: []rivertype.JobState{rivertype.JobStateAvailable, rivertype.JobStatePending, rivertype.JobStateRetryable, rivertype.JobStateRunning, rivertype.JobStateScheduled}}})
	if e != nil {
		return false, fmt.Errorf("enqueue geo fetch: %w", e)
	}
	return !result.UniqueSkippedAsDuplicate, nil
}

func enqueue(ctx context.Context, client *river.Client[pgx.Tx], tx Tx, id uuid.UUID) error {
	_, err := enqueueIfNew(ctx, client, tx, id)
	return err
}

// EnqueueRuleFetch shares the scheduler's queue and its source lock. A manual
// retry joining an existing job leaves that worker's source snapshot valid.
func EnqueueRuleFetch(ctx context.Context, pool *pgxpool.Pool, tx Tx, id uuid.UUID) error {
	q := sqlcgen.New(tx)
	source, err := q.LockedGeoSource(ctx, id)
	if err != nil {
		return fmt.Errorf("lock rule geo source: %w", err)
	}
	if source.SourceType != "rule-url" {
		if source.SourceType == "rule-manual" {
			return ErrRuleURL
		}
		return pgx.ErrNoRows
	}
	if source.Url == nil || CheckRuleURL(*source.Url) != nil {
		return ErrRuleURL
	}
	p, err := geoProducer(pool)
	if err != nil {
		return err
	}
	inserted, err := enqueueIfNew(ctx, p, tx, id)
	if err != nil || !inserted {
		return err
	}
	if err := q.CheckingGeoSource(ctx, id); err != nil {
		return fmt.Errorf("mark rule geo source checking: %w", err)
	}
	return nil
}
func EnqueueFetch(ctx context.Context, pool *pgxpool.Pool, tx Tx, id uuid.UUID) error {
	p, e := geoProducer(pool)
	if e != nil {
		return e
	}
	return enqueue(ctx, p, tx, id)
}
func EnqueueDue(ctx context.Context, pool *pgxpool.Pool, now time.Time) (int, error) {
	p, e := geoProducer(pool)
	if e != nil {
		return 0, e
	}
	tx, e := pool.Begin(ctx)
	if e != nil {
		return 0, fmt.Errorf("begin geo schedule: %w", e)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	ids, e := sqlcgen.New(tx).DueGeoURLs(ctx, now)
	if e != nil {
		return 0, fmt.Errorf("read due geo sources: %w", e)
	}
	count := 0
	for _, id := range ids {
		inserted, e := enqueueIfNew(ctx, p, tx, id)
		if e != nil {
			return 0, e
		}
		if inserted {
			count++
		}
	}
	if e = tx.Commit(ctx); e != nil {
		return 0, fmt.Errorf("commit geo schedule: %w", e)
	}
	return count, nil
}
func builtins(ctx context.Context, pool *pgxpool.Pool, p *river.Client[pgx.Tx]) error {
	tx, e := pool.Begin(ctx)
	if e != nil {
		return fmt.Errorf("open built-in geo sources: %w", e)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	q := sqlcgen.New(tx)
	for _, kind := range []string{"geosite", "geoip"} {
		tag, _ := pinned(kind)
		if e = q.EnsureBuiltinGeo(ctx, sqlcgen.EnsureBuiltinGeoParams{ID: uuid.New(), Name: kind, Kind: kind, Tag: &tag}); e != nil {
			return fmt.Errorf("ensure built-in geo source: %w", e)
		}
		id, e := q.GeoBuiltinID(ctx, kind)
		if e != nil {
			return fmt.Errorf("read built-in geo ID: %w", e)
		}
		s, e := q.GeoFetchSnapshot(ctx, id)
		if e != nil {
			return fmt.Errorf("read built-in geo pin: %w", e)
		}
		if s.Sha256 == nil || *s.Sha256 != BuiltinSHA(kind) {
			if e = enqueue(ctx, p, tx, id); e != nil {
				return e
			}
		}
	}
	if e = tx.Commit(ctx); e != nil {
		return fmt.Errorf("commit built-in geo sources: %w", e)
	}
	return nil
}
func RunWorker(ctx context.Context, pool *pgxpool.Pool, logger *slog.Logger, onRuleChange func(context.Context, Tx, uuid.UUID) error) error {
	client := geoClient()
	defer client.CloseIdleConnections()
	ruleClient := geoClientFor(CheckRuleURL, allowedRuleIP)
	defer ruleClient.CloseIdleConnections()
	workers := river.NewWorkers()
	river.AddWorker(workers, &fetchWorker{service: &fetchStore{
		pool:         pool,
		download:     func(ctx context.Context, s downloadSpec) fetched { return fetch(ctx, client, s) },
		onRuleChange: onRuleChange,
		downloadRule: func(ctx context.Context, address, kind string) ruleDownload {
			return fetchRuleSource(ctx, ruleClient, address, kind)
		},
	}})
	p, e := river.NewClient(riverpgxv5.New(pool), &river.Config{Schema: "panel", Logger: logger, Workers: workers, Queues: map[string]river.QueueConfig{geoQueue: {MaxWorkers: 1}}})
	if e != nil {
		return fmt.Errorf("initialize geo fetch worker: %w", e)
	}
	if e = builtins(ctx, pool, p); e != nil {
		return e
	}
	if e = p.Start(ctx); e != nil {
		return fmt.Errorf("start geo fetch worker: %w", e)
	}
	<-ctx.Done()
	stop, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if e = p.StopAndCancel(stop); e != nil {
		return fmt.Errorf("stop geo fetch worker: %w", e)
	}
	return nil
}
