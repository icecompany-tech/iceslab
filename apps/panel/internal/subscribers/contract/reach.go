// Package contract is what Subscribers give the contexts above them (codex, rule 13):
// the stable part, it only grows (rule 21).
package contract

import (
	"context"

	"github.com/google/uuid"
)

// HostRef is a host and the profile its binding serves.
type HostRef struct {
	HostID, ProfileID uuid.UUID
}

// HostReach is who is handed one host: squads, and people in them counted once.
// ActiveUsers are those of them whose status is active.
type HostReach struct {
	Squads      int
	Users       int
	ActiveUsers []uuid.UUID
}

// Reach answers who a host reaches by the squads' rule: a squad holding the host's
// profile hands out every host of it when it has no host rows, else only those
// (hosts.service.ts:212-230). Deleted people are not counted.
type Reach struct{ store *store }

// OfHosts gives the reach of each host asked about.
func (r *Reach) OfHosts(ctx context.Context, hosts []HostRef) (map[uuid.UUID]HostReach, error) {
	return r.store.ofHosts(ctx, hosts)
}

// Grant is one squad that hands out a profile: its host rows, none meaning every
// host of the profile, and its people who are not deleted.
type Grant struct {
	Narrowed bool
	Hosts    []uuid.UUID
	Members  []uuid.UUID
}

// UsersOfProfiles gives, for each profile asked about, the people its squads hold,
// each counted once (profiles.service.ts:298-319).
func (r *Reach) UsersOfProfiles(ctx context.Context, profiles []uuid.UUID) (map[uuid.UUID]int, error) {
	return r.store.usersOfProfiles(ctx, profiles)
}

// GrantsOf gives the squads that hand out a profile.
func (r *Reach) GrantsOf(ctx context.Context, profile uuid.UUID) ([]Grant, error) {
	return r.store.grantsOf(ctx, profile)
}
