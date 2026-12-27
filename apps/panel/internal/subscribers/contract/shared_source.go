package contract

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"time"

	"github.com/google/uuid"

	catalog "github.com/icecompany-tech/iceslab/apps/panel/internal/catalog/contract"
	fleet "github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/contract"
	personalsource "github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/contract/productaccess/personal_source"
	userqueries "github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/users/sqlcgen"
	topology "github.com/icecompany-tech/iceslab/apps/panel/internal/topology/contract"
)

// VerifySharedSourceSquad checks the named squad in the same snapshot as
// PersonalSourceGrant. It uses read-only queries and leaves lease and product
// assignment authorization to PersonalSourceGrant and its caller.
func VerifySharedSourceSquad(ctx context.Context, tx personalsource.Tx, userID, bindingID, nodeID, squadID uuid.UUID, now time.Time) error {
	if tx == nil || userID == uuid.Nil || bindingID == uuid.Nil || nodeID == uuid.Nil || squadID == uuid.Nil || now.IsZero() {
		return ErrPersonalSourceDenied
	}

	q := userqueries.New(tx)
	users, err := q.LiveUsers(ctx, &userID)
	if err != nil {
		return fmt.Errorf("read shared source account: %w", err)
	}
	if len(users) != 1 || users[0].ID != userID {
		return ErrPersonalSourceDenied
	}
	memberships, err := q.Memberships(ctx, &userID)
	if err != nil {
		return fmt.Errorf("read shared source memberships: %w", err)
	}
	if !sharedSourceSquadMember(users[0], memberships, squadID, now) {
		return ErrPersonalSourceDenied
	}

	gates := NewGates(tx, GateSources{
		Bindings: catalog.NewPushed(tx),
		Nodes:    fleet.NewNodes(tx),
		Topology: topology.NewReader(tx),
	})
	reach, err := gates.reachedAt(ctx, []uuid.UUID{squadID}, nodeID)
	if err != nil {
		return err
	}
	if !reach.sharedSourceBindingReached(bindingID, nodeID, squadID) {
		return ErrPersonalSourceDenied
	}
	return nil
}

func sharedSourceSquadMember(user userqueries.LiveUsersRow, memberships []userqueries.MembershipsRow, squadID uuid.UUID, now time.Time) bool {
	if user.Status != "active" || user.SubRevokedAt != nil || (user.ExpireAt != nil && !now.Before(*user.ExpireAt)) {
		return false
	}
	var protocols []string
	if err := json.Unmarshal(user.EnabledProtocols, &protocols); err != nil || !slices.Contains(protocols, "xray") {
		return false
	}
	return slices.ContainsFunc(memberships, func(m userqueries.MembershipsRow) bool {
		return m.UserID == user.ID && m.GroupID == squadID
	})
}

func (r bindingReach) sharedSourceBindingReached(bindingID, nodeID, squadID uuid.UUID) bool {
	binding, ok := r.personalSourceBinding(bindingID, nodeID)
	if !ok {
		return false
	}
	// Use the original squad reach. Ordinary product authorization withholds
	// a shared grant while the user's personal lease is present.
	return slices.ContainsFunc(r.bySquad[squadID], func(b catalog.ServedBinding) bool {
		return b.ID == bindingID && b.NodeID == nodeID && b.ProfileID == binding.ProfileID && b.Protocol == "xray" && len(b.HostIDs) != 0
	})
}
