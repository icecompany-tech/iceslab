// Package audit serves the operator's audit log.
package audit

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/journal/audit/sqlcgen"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/journal/contract"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/httpjson"
	"strconv"
	"strings"
)

type Store struct{ db *sqlcgen.Queries }

func NewStore(db sqlcgen.DBTX) *Store { return &Store{db: sqlcgen.New(db)} }

type event struct {
	ID            string          `json:"id"`
	At            string          `json:"at"`
	Actor         contract.Party  `json:"actor"`
	Action        string          `json:"action"`
	Target        contract.Party  `json:"target"`
	Outcome       string          `json:"outcome"`
	Refusal       *string         `json:"refusal"`
	Detail        json.RawMessage `json:"detail"`
	SourceNetwork *string         `json:"sourceNetwork"`
}
type page struct {
	Events     []event `json:"events"`
	NextCursor *string `json:"nextCursor"`
}

func (s *Store) list(ctx context.Context, q filter) (page, error) {
	matcher, _ := json.Marshal(struct {
		IDs []string `json:"userIds"`
	}{[]string{q.rawTargetID}})
	args := sqlcgen.AuditEventsParams{Action: q.action, Outcome: q.outcome, ActorID: q.actorID, TargetKind: q.targetKind, TargetID: q.targetID,
		BulkMatch: matcher, FromAt: q.from, ToAt: q.to, RowLimit: q.limit + 1}
	// Fastify prefixes each LIKE metacharacter with two backslashes before
	// passing the contains filter to Prisma. Existing searches depend on this pattern.
	args.Search = strings.NewReplacer(`\`, `\\\`, "%", `\\%`, "_", `\\_`).Replace(q.search)
	if q.cursor != "" {
		at, id, err := decodeCursor(q.cursor)
		if err != nil {
			return page{}, err
		}
		args.CursorAt = &at
		args.CursorID = id
	}
	rows, err := s.db.AuditEvents(ctx, args)
	if err != nil {
		return page{}, errors.New("audit log unavailable")
	}
	out := page{Events: make([]event, 0, len(rows))}
	for i, r := range rows {
		if i == int(q.limit) {
			last := out.Events[i-1]
			c := encodeCursor(last.At, last.ID)
			out.NextCursor = &c
			break
		}
		out.Events = append(out.Events, event{ID: strconv.FormatInt(r.ID, 10), At: httpjson.ISO(r.At), Actor: contract.Party{Kind: r.ActorKind, ID: r.ActorID, Label: r.ActorLabel}, Action: r.Action,
			Target: contract.Party{Kind: r.TargetKind, ID: r.TargetID, Label: r.TargetLabel}, Outcome: r.Outcome, Refusal: r.Refusal, Detail: r.Detail, SourceNetwork: r.SourceNetwork})
	}
	return out, nil
}
