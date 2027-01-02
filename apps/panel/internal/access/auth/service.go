package auth

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"time"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
)

// TokenRow and AdminRow are what the store answers.
type TokenRow struct {
	ID         string
	Name       string
	Scopes     []string
	Operations []string
	AdminID    string
	LastUsed   time.Time
	HasLast    bool
}

type AdminRow struct {
	ID      string
	Role    string
	Label   string
	Deleted bool
}

// Store is what the check reads.
type Store interface {
	TokenByHash(ctx context.Context, hash string) (TokenRow, bool, error)
	TouchToken(ctx context.Context, id string, at time.Time) error
	AdminByID(ctx context.Context, id string) (AdminRow, bool, error)
	SessionState(ctx context.Context, jti, adminID string, issuedMs float64) (SessionState, error)
}

// Verifier checks credentials.
type Verifier struct {
	secret  []byte
	store   Store
	clock   kernel.Clock
	onError func(string, error)
}

// NewVerifier makes the check. onError hears what a refusal does not say.
func NewVerifier(secret []byte, s Store, clock kernel.Clock, onError func(string, error)) *Verifier {
	return &Verifier{secret: secret, store: s, clock: clock, onError: onError}
}

const touchTimeout = 5 * time.Second

var errBadToken = errors.New("bad token")

// Verify runs the checks in the old hook's order (auth/auth.hook.ts:120-193).
func (v *Verifier) Verify(ctx context.Context, c Credentials) (kernel.Principal, *kernel.Refusal) {
	if plaintext, ok := apiToken(c); ok {
		p, found, refusal := v.byToken(ctx, plaintext)
		if refusal != nil {
			return kernel.Principal{}, refusal
		}
		if found {
			return p, nil
		}
		// An unknown icp_ token falls through to the JWT check and fails there.
	}
	token, ok := lookupToken(c)
	if !ok {
		return kernel.Principal{}, refuseInvalid()
	}
	verified, err := verifyHS256(token, v.secret, v.clock.Now())
	if err != nil {
		return kernel.Principal{}, refuseInvalid()
	}
	issued, ok := sessionClaims(verified)
	if !ok {
		return kernel.Principal{}, refuseInvalid()
	}
	state, err := v.store.SessionState(ctx, verified.JTI, verified.Sub, issued)
	if err != nil {
		v.report("session state", err)
		return kernel.Principal{}, refuseUnavailable()
	}
	switch state {
	case SessionSignedOut:
		return kernel.Principal{}, refuseSignedOut()
	case SessionEnded:
		return kernel.Principal{}, refuseEnded()
	case SessionLive:
	}
	admin, found, err := v.store.AdminByID(ctx, verified.Sub)
	if err != nil {
		v.report("admin lookup", err)
		return kernel.Principal{}, refuseStoreError()
	}
	if !found || admin.Deleted {
		return kernel.Principal{}, refuseNoAdmin()
	}
	return kernel.Principal{AdminID: admin.ID, AdminLabel: admin.Label, Role: admin.Role}, nil
}

func (v *Verifier) byToken(ctx context.Context, plaintext string) (kernel.Principal, bool, *kernel.Refusal) {
	sum := sha256.Sum256([]byte(plaintext))
	row, found, err := v.store.TokenByHash(ctx, hex.EncodeToString(sum[:]))
	if err != nil {
		v.report("token lookup", err)
		return kernel.Principal{}, false, refuseStoreError()
	}
	if !found {
		return kernel.Principal{}, false, nil
	}
	if now := v.clock.Now(); needsTouch(row.LastUsed, row.HasLast, now) {
		// The seam api_tokens.last_used_at: the same column as the old backend,
		// best effort, the request does not wait on or fail by it.
		go func(id string) {
			touchCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), touchTimeout)
			defer cancel()
			if err := v.store.TouchToken(touchCtx, id, now); err != nil {
				v.report("token touch", err)
			}
		}(row.ID)
	}
	return tokenPrincipal(row), true, nil
}

func (v *Verifier) report(what string, err error) {
	if v.onError != nil {
		v.onError(what, err)
	}
}
