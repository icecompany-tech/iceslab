// Package heartbeat authenticates node status requests, including tombstones.
package heartbeat

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"strings"

	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/heartbeat/sqlcgen"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

type Store struct {
	lookup func(context.Context, uuid.UUID) (sqlcgen.IdentityRow, error)
}

func New(pool *pgxpool.Pool) *Store { return &Store{lookup: sqlcgen.New(pool).Identity} }

// HeartbeatStatus never reveals a deletion until the signature is verified.
func (s *Store) HeartbeatStatus(ctx context.Context, token string) (uuid.UUID, string, error) {
	raw, sig, ok := strings.Cut(token, ".")
	if !ok || len(raw) != 36 || len(sig) != base64.RawURLEncoding.EncodedLen(sha256.Size) {
		return uuid.Nil, "invalid", nil
	}
	id, err := uuid.Parse(raw)
	if err != nil || id.Version() != 4 || id.Variant() != uuid.RFC4122 {
		return uuid.Nil, "invalid", nil
	}
	row, err := s.lookup(ctx, id)
	if errors.Is(err, pgx.ErrNoRows) {
		return uuid.Nil, "invalid", nil
	}
	if err != nil {
		return uuid.Nil, "", errors.New("heartbeat lookup unavailable")
	}
	mac := hmac.New(sha256.New, row.HeartbeatSecret)
	mac.Write([]byte(raw))
	expected := base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
	if len(row.HeartbeatSecret) == 0 || !hmac.Equal([]byte(expected), []byte(sig)) {
		return uuid.Nil, "invalid", nil
	}
	if row.Gone {
		return id, "gone", nil
	}
	if row.Status == "disabled" {
		return id, "disabled", nil
	}
	return id, "active", nil
}
