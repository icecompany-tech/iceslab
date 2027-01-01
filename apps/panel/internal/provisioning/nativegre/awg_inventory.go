package nativegre

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"
	wire "github.com/icecompany-tech/iceslab/packages/contract"
)

// A sweep may observe or revoke an existing route, never install it.
type awgRouteAgent interface {
	revokeEndpoint
	ReadInventory(context.Context, uuid.UUID) (wire.NativeGREInventory, error)
}

// awgRouteClosed separates a terminal deny from ambiguous loss of contact.
// A retained owner is corroborated by the node's closed file journal even
// after a process-generation change. It cannot authorize a fresh admission.
// One terminal endpoint is enough to withdraw the pair. Neither snapshot
// substitutes for either of the two mandatory revoke receipts.
func awgRouteClosed(ctx context.Context, agent awgRouteAgent, r Record, now func() time.Time) (bool, error) {
	var reports [2]wire.NativeGREInventory
	// The registered transport shares the link's pinned PostgreSQL session.
	// Read serially, with a bounded budget before the ordered withdrawals.
	for i, end := range [2]wire.NativeGREEnd{r.Plan.Entry, r.Plan.Exit} {
		if err := ctx.Err(); err != nil {
			return false, fmt.Errorf("read AWG route inventory: %w", err)
		}
		read, cancel := context.WithTimeout(ctx, time.Second)
		s, err := agent.ReadInventory(read, end.NodeID)
		if err == nil && read.Err() == nil {
			reports[i] = s
		}
		cancel()
	}
	at := now()
	for i, side := range [2]Side{Entry, Exit} {
		f := r.fence(side)
		s := reports[i]
		probe := r.EntryProbe
		if side == Exit {
			probe = r.ExitProbe
		}
		if s.Validate(f.NodeID, at) != nil || s.ObservedAt.Before(probe.ObservedAt) {
			continue
		}
		for _, claim := range s.Retained {
			if matchesClaim(claim, r.Plan, r.PlanSHA256) && matchesRetainedResources(claim.Resources, r.Plan) {
				return true, nil
			}
		}
	}
	a := Admission{snapshots: &reports}
	if !a.hasActivePermits(r, at, []Side{Entry, Exit}) {
		return false, wire.ErrNativeGREUnready
	}
	return false, nil
}
