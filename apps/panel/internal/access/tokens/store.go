// Package tokens manages the operator's API credentials.
package tokens

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/access/tokens/sqlcgen"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/httpjson"
)

type Public struct {
	ID         uuid.UUID       `json:"id"`
	Name       string          `json:"name"`
	Scopes     json.RawMessage `json:"scopes"`
	Operations []string        `json:"operations"`
	Revision   int32           `json:"revision"`
	LastUsedAt *string         `json:"lastUsedAt"`
	CreatedAt  string          `json:"createdAt"`
}

type Audit struct {
	Action  string
	ID      *uuid.UUID
	Label   string
	Detail  map[string]any
	Refusal string
}

type Recorder func(context.Context, pgx.Tx, Audit) error

type Store struct {
	pool   *pgxpool.Pool
	record Recorder
}

func New(pool *pgxpool.Pool, record Recorder) *Store { return &Store{pool: pool, record: record} }

func publicScopes(raw []byte) json.RawMessage {
	if len(raw) > 0 && raw[0] == '[' {
		return json.RawMessage(raw)
	}
	return json.RawMessage("[]")
}

func publicOf(row sqlcgen.PublicTokensRow) Public {
	out := Public{ID: row.ID, Name: row.Name, Scopes: publicScopes(row.Scopes), Revision: row.Revision, CreatedAt: httpjson.ISO(row.CreatedAt)}
	if row.Operations != nil {
		// Preserve SQL NULL separately. A malformed explicit list grants no operations.
		var entries []*string
		if err := json.Unmarshal(row.Operations, &entries); err == nil {
			out.Operations = make([]string, 0, len(entries))
			for _, entry := range entries {
				if entry == nil {
					out.Operations = []string{}
					break
				}
				out.Operations = append(out.Operations, *entry)
			}
		} else {
			out.Operations = []string{}
		}
	}
	if row.LastUsedAt != nil {
		out.LastUsedAt = new(httpjson.ISO(*row.LastUsedAt))
	}
	return out
}

func list(ctx context.Context, q *sqlcgen.Queries, id *uuid.UUID) ([]Public, error) {
	rows, err := q.PublicTokens(ctx, id)
	if err != nil {
		return nil, fmt.Errorf("read API token metadata: %w", err)
	}
	public := make([]Public, 0, len(rows))
	for _, row := range rows {
		public = append(public, publicOf(row))
	}
	return public, nil
}

func (s *Store) lookup(ctx context.Context, id *uuid.UUID) ([]Public, error) {
	return list(ctx, sqlcgen.New(s.pool), id)
}

type edit struct {
	name               *string
	scopes, operations []string
	setOperations      bool
	revision           int64
}

func (e edit) changed() []string {
	var names []string
	if e.name != nil {
		names = append(names, "name")
	}
	if e.scopes != nil {
		names = append(names, "scopes")
	}
	if e.setOperations {
		names = append(names, "operations")
	}
	return names
}

func auditScopes(raw json.RawMessage) map[string]any {
	var scopes []any
	if err := json.Unmarshal(raw, &scopes); err != nil || len(scopes) == 0 {
		scopes = []any{"*"}
	}
	return map[string]any{"scopes": scopes}
}

func encodeList(v []string) []byte {
	if v == nil {
		return nil
	}
	// A slice of strings is always JSON-encodable.
	body, _ := json.Marshal(v)
	return body
}

func nameTaken(ctx context.Context, q *sqlcgen.Queries, name string, except *uuid.UUID) (bool, error) {
	if err := q.LockTokenName(ctx, name); err != nil {
		return false, fmt.Errorf("serialize token name assignment: %w", err)
	}
	taken, err := q.TokenNameTaken(ctx, sqlcgen.TokenNameTakenParams{Name: name, ExceptID: except})
	if err != nil {
		return false, fmt.Errorf("check token name: %w", err)
	}
	return taken, nil
}

func nameConflict(name string) *httpjson.Answer {
	return &httpjson.Answer{Status: 409, Body: map[string]any{"error": "CONFLICT", "message": "API token \"" + name + "\" already exists"}}
}

func missing() *httpjson.Answer {
	return &httpjson.Answer{Status: 404, Body: map[string]any{"error": "NOT_FOUND"}}
}
func stale(revision int32) *httpjson.Answer {
	return &httpjson.Answer{Status: 409, Body: map[string]any{"error": "TOKEN_REVISION_CONFLICT", "currentRevision": revision}}
}

type change func(*sqlcgen.Queries, *Audit) (*httpjson.Answer, error)

// A completed mutation and its audit entry have the same durable boundary.
// Expected refusals carry no data changes and commit their own audit entry.
func (s *Store) transaction(ctx context.Context, event Audit, apply change) (*httpjson.Answer, error) {
	var refusal *httpjson.Answer
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		var err error
		refusal, err = apply(sqlcgen.New(tx), &event)
		if err != nil {
			return err
		}
		if event.Action == "" {
			return nil
		}
		if refusal != nil {
			event.Refusal, _ = refusal.Body["error"].(string)
		}
		if s.record == nil {
			return errors.New("API token audit unavailable")
		}
		return s.record(ctx, tx, event)
	})
	if err != nil {
		return nil, fmt.Errorf("save API token transaction: %w", err)
	}
	return refusal, nil
}

type Created struct {
	Public
	Token string `json:"token"`
}

func (s *Store) create(ctx context.Context, admin uuid.UUID, input edit) (Created, *httpjson.Answer, error) {
	// Empty scopes are reserved for already-issued legacy grants.
	if len(input.scopes) == 0 {
		var fields tokenFields
		fields.length("array", []any{"scopes"}, 0, 1, 32)
		return Created{}, httpjson.Refused(400, fields.Refusal()), nil
	}
	var secret [32]byte
	if _, err := rand.Read(secret[:]); err != nil {
		return Created{}, nil, fmt.Errorf("generate API token: %w", err)
	}
	plain := "icp_" + base64.RawURLEncoding.EncodeToString(secret[:])
	sum := sha256.Sum256([]byte(plain))
	id := uuid.New()
	event := Audit{Action: "apiToken.create", Label: *input.name, Detail: auditScopes(encodeList(input.scopes))}
	var result Created
	refused, err := s.transaction(ctx, event, func(q *sqlcgen.Queries, a *Audit) (*httpjson.Answer, error) {
		exists, err := nameTaken(ctx, q, *input.name, nil)
		if err != nil {
			return nil, err
		}
		if exists {
			return nameConflict(*input.name), nil
		}
		err = q.CreateToken(ctx, sqlcgen.CreateTokenParams{ID: id, Name: *input.name, TokenHash: hex.EncodeToString(sum[:]), Scopes: encodeList(input.scopes), Operations: encodeList(input.operations), AdminID: admin})
		if err != nil {
			return nil, fmt.Errorf("insert token: %w", err)
		}
		rows, err := list(ctx, q, &id)
		if err != nil {
			return nil, err
		}
		if len(rows) != 1 {
			return nil, errors.New("could not read created token")
		}
		result = Created{Public: rows[0], Token: plain}
		a.ID = &id
		return nil, nil
	})
	if refused != nil || err != nil {
		return Created{}, refused, err
	}
	return result, nil, nil
}

func (s *Store) update(ctx context.Context, id uuid.UUID, spelling string, input edit) (Public, *httpjson.Answer, error) {
	event := Audit{Action: "apiToken.update", ID: &id, Label: spelling, Detail: map[string]any{"changed": input.changed()}}
	if input.name != nil {
		event.Label = *input.name
	}
	var result Public
	refused, err := s.transaction(ctx, event, func(q *sqlcgen.Queries, a *Audit) (*httpjson.Answer, error) {
		rows, err := list(ctx, q, &id)
		if err != nil {
			return nil, err
		}
		if len(rows) == 0 {
			return missing(), nil
		}
		old := rows[0]
		if int64(old.Revision) != input.revision {
			return stale(old.Revision), nil
		}
		if input.name != nil && *input.name != old.Name {
			taken, err := nameTaken(ctx, q, *input.name, &id)
			if err != nil {
				return nil, err
			}
			if taken {
				return nameConflict(*input.name), nil
			}
		}
		count, err := q.UpdateToken(ctx, sqlcgen.UpdateTokenParams{ID: id, Revision: old.Revision, Name: input.name, Scopes: encodeList(input.scopes), Operations: encodeList(input.operations), SetOperations: input.setOperations})
		if err != nil {
			return nil, fmt.Errorf("update token revision: %w", err)
		}
		rows, err = list(ctx, q, &id)
		if err != nil {
			return nil, err
		}
		if len(rows) == 0 {
			return missing(), nil
		}
		if count == 0 {
			return stale(rows[0].Revision), nil
		}
		result = rows[0]
		a.Label = result.Name
		return nil, nil
	})
	if refused != nil || err != nil {
		return Public{}, refused, err
	}
	return result, nil, nil
}

func (s *Store) remove(ctx context.Context, id uuid.UUID, spelling string) (*httpjson.Answer, error) {
	return s.transaction(ctx, Audit{Action: "apiToken.revoke", ID: &id}, func(q *sqlcgen.Queries, a *Audit) (*httpjson.Answer, error) {
		row, err := q.DeleteToken(ctx, id)
		if errors.Is(err, pgx.ErrNoRows) {
			a.Action = ""
			return httpjson.MissingID("API token", spelling), nil
		}
		if err != nil {
			return nil, fmt.Errorf("revoke token: %w", err)
		}
		a.Label = row.Name
		a.Detail = auditScopes(publicScopes(row.Scopes))
		return nil, nil
	})
}
