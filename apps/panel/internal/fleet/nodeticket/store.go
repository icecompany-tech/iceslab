// Package nodeticket issues and consumes single-use network installation tickets.
package nodeticket

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"regexp"
	"time"

	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/nodeticket/sqlcgen"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
	"github.com/jackc/pgx/v5"
)

const lifetime = 15 * time.Minute

type refusal string

// Error preserves the public Fastify refusal wording.
func (r refusal) Error() string { return "Bootstrap token " + string(r) }

const (
	ErrNotFound refusal = "not_found"
	ErrExpired  refusal = "expired"
	ErrConsumed refusal = "consumed"
)

var networkToken = regexp.MustCompile("^bs_[A-Za-z0-9_-]{1,61}$")

// Ticket's bearer value is returned to the operator only after committing.
type Ticket struct {
	Token     string
	ExpiresAt time.Time
}

// Issue inserts a ticket in the caller's transaction. Fastify can redeem the
// same token during the migration; a bf_ file ticket has a different protocol.
func Issue(ctx context.Context, tx pgx.Tx, nodeID uuid.UUID, clock kernel.Clock) (Ticket, error) {
	var nonce [24]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return Ticket{}, errors.New("generate bootstrap token")
	}
	id, err := uuid.NewRandom()
	if err != nil {
		return Ticket{}, errors.New("generate bootstrap ticket ID")
	}
	t := Ticket{Token: "bs_" + base64.RawURLEncoding.EncodeToString(nonce[:]), ExpiresAt: clock.Now().UTC().Truncate(time.Millisecond).Add(lifetime)}
	err = sqlcgen.New(tx).InsertBootstrapTicket(ctx, sqlcgen.InsertBootstrapTicketParams{ID: id, NodeID: nodeID, Token: t.Token, ExpiresAt: t.ExpiresAt})
	// The PostgreSQL detail for a unique constraint can contain a bearer.
	if err != nil {
		return Ticket{}, errors.New("store bootstrap ticket")
	}
	return t, nil
}

// Claim checks the current node and consumes its ticket within a ReadCommitted
// transaction. validate resolves the current install catalog before consumption.
// Commit before generating or returning the fresh payload to the installer.
func Claim(ctx context.Context, tx pgx.Tx, token string, clock kernel.Clock, validate func(context.Context, pgx.Tx, uuid.UUID) error) (uuid.UUID, error) {
	if !networkToken.MatchString(token) {
		return uuid.Nil, ErrNotFound
	}
	if validate == nil {
		return uuid.Nil, errors.New("bootstrap catalog validation unavailable")
	}
	q := sqlcgen.New(tx)
	row, err := q.LockBootstrapTicket(ctx, token)
	if errors.Is(err, pgx.ErrNoRows) {
		return uuid.Nil, ErrNotFound
	}
	if err != nil {
		return uuid.Nil, errors.New("read bootstrap ticket")
	}
	if row.ConsumedAt != nil {
		return uuid.Nil, ErrConsumed
	}
	if !clock.Now().Before(row.ExpiresAt) {
		return uuid.Nil, ErrExpired
	}
	if row.DeletedAt != nil {
		return uuid.Nil, ErrNotFound
	}
	if err = validate(ctx, tx, row.NodeID); err != nil {
		return uuid.Nil, err
	}
	n, err := q.ConsumeBootstrapTicket(ctx, sqlcgen.ConsumeBootstrapTicketParams{ID: row.ID, NowAt: clock.Now().UTC()})
	if err != nil {
		return uuid.Nil, errors.New("claim bootstrap ticket")
	}
	// Locked row and node survive until commit. Only the deadline can move.
	if n == 0 {
		return uuid.Nil, ErrExpired
	}
	return row.NodeID, nil
}
