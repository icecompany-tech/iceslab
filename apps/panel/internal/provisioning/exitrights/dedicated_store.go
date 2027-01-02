package exitrights

import (
	"context"
	"time"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/contract/addressinventory"
)

// ReserveDedicated accepts the product authority's grant and a node, never a
// client-supplied catalog. The store chooses the primary under inventory locks
// in the same serializable transaction that claims the entire node.
func (s *Store) ReserveDedicated(ctx context.Context, input LeaseRequest) (Lease, error) {
	c := input.Candidate
	if c.Scope != ScopeDedicated || len(input.Candidates) != 0 || c.GroupID != "" ||
		(c.ID == "" && c.PublicIP != "") || input.Request.UserID == "" {
		return Lease{}, ErrInvalidRequest
	}
	if _, ok := input.Request.priority(c); !ok {
		return Lease{}, ErrNoAccess
	}
	return s.reserve(ctx, input, true)
}

// The inventory is locked, but its freshness and the lease lifetime are
// wall-clock limits. Waiting for resource or trigger locks can consume either.
func (s *Store) checkDedicatedDeadlines(observed, expires time.Time) error {
	now := s.now().UTC()
	if observed.After(now) || !now.Before(observed.Add(addressinventory.MaxAge)) {
		return ErrUnconfirmed
	}
	if !now.Before(expires) {
		return ErrExpired
	}
	return nil
}

func (s *Store) projectDedicated(l Lease, inv addressinventory.Inventory) ([]DedicatedAddress, error) {
	observed, err := time.Parse(time.RFC3339Nano, inv.ObservedAt)
	if err != nil {
		return nil, ErrUnconfirmed
	}
	if err := s.checkDedicatedDeadlines(observed, l.ExpiresAt); err != nil {
		return nil, err
	}
	primary, err := selectDedicatedAddress(inv, l.CandidateID, l.PublicIP)
	if err != nil {
		return nil, err
	}
	out := []DedicatedAddress{primary}
	for _, a := range inv.Addresses {
		if dedicatedHost(a) && a.ID != primary.ID {
			out = append(out, DedicatedAddress{ID: a.ID, PublicIP: a.PublicIP})
		}
	}
	return out, nil
}
