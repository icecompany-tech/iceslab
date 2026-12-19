// Package nodeticket issues and consumes single-use network installation tickets.
package nodeticket

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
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

// FileSettings is the node-bound input used for an offline (HTTP/file) install.
// The signature prevents a file ticket from being replayed for another node.
type FileSettings struct {
	NodeID                               uuid.UUID
	Name, Address                        string
	IntendedEngines                      []string
	Hardening, CoreVersions, CoreRecipes json.RawMessage
	HeartbeatSecret                      []byte
}

func fileSignature(s FileSettings, nonce string) string {
	b, _ := json.Marshal([]any{"node-bootstrap-file/v1", nonce, s.NodeID, s.Name, s.Address, s.IntendedEngines, s.Hardening, s.CoreVersions, s.CoreRecipes})
	h := hmac.New(sha256.New, s.HeartbeatSecret)
	_, _ = h.Write(b)
	return base64.RawURLEncoding.EncodeToString(h.Sum(nil)[:16])
}

// VerifyFile checks that a file token still describes the current node
// settings. It intentionally does not consume the ticket.
func VerifyFile(s FileSettings, token string) bool {
	if len(token) != 57 || token[:3] != "bf_" {
		return false
	}
	nonce := token[3:35]
	want := fileSignature(s, nonce)
	return subtle.ConstantTimeCompare([]byte(want), []byte(token[35:])) == 1
}

// IssueFile creates the one-shot token used when the panel cannot be reached
// by the installing node. The raw token is never returned from storage queries.
func IssueFile(ctx context.Context, tx pgx.Tx, s FileSettings, clock kernel.Clock) (Ticket, error) {
	var nonce [24]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return Ticket{}, errors.New("generate file bootstrap token")
	}
	n := base64.RawURLEncoding.EncodeToString(nonce[:])
	t := Ticket{Token: "bf_" + n + fileSignature(s, n), ExpiresAt: clock.Now().UTC().Truncate(time.Millisecond).Add(lifetime)}
	id, err := uuid.NewRandom()
	if err != nil {
		return Ticket{}, errors.New("generate file bootstrap ticket ID")
	}
	if err = sqlcgen.New(tx).InsertBootstrapTicket(ctx, sqlcgen.InsertBootstrapTicketParams{ID: id, NodeID: s.NodeID, Token: t.Token, ExpiresAt: t.ExpiresAt}); err != nil {
		return Ticket{}, errors.New("store file bootstrap ticket")
	}
	return t, nil
}

// ClaimFile consumes a file ticket after validating the node and current
// settings. Validation runs while the row is locked and before consumption.
func ClaimFile(ctx context.Context, tx pgx.Tx, nodeID uuid.UUID, token string, clock kernel.Clock, validate func(context.Context, pgx.Tx) error) error {
	if len(token) < 4 || token[:3] != "bf_" {
		return ErrNotFound
	}
	row, err := sqlcgen.New(tx).LockBootstrapTicket(ctx, token)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return errors.New("read file bootstrap ticket")
	}
	if row.NodeID != nodeID {
		return ErrNotFound
	}
	if err != nil {
		return errors.New("read file bootstrap ticket")
	}
	if row.DeletedAt != nil {
		return ErrNotFound
	}
	if row.ConsumedAt != nil {
		return ErrConsumed
	}
	if !clock.Now().Before(row.ExpiresAt) {
		return ErrExpired
	}
	if validate != nil {
		if err := validate(ctx, tx); err != nil {
			return err
		}
	}
	n, err := sqlcgen.New(tx).ConsumeBootstrapTicket(ctx, sqlcgen.ConsumeBootstrapTicketParams{ID: row.ID, NowAt: clock.Now().UTC()})
	if n == 0 {
		return ErrExpired
	}
	if err != nil {
		return errors.New("claim file bootstrap ticket")
	}
	return nil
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
