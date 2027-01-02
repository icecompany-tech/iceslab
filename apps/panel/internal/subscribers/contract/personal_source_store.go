package contract

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/google/uuid"

	catalog "github.com/icecompany-tech/iceslab/apps/panel/internal/catalog/contract"
	fleet "github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/contract"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/contract/productaccess"
	personalsource "github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/contract/productaccess/personal_source"
	topology "github.com/icecompany-tech/iceslab/apps/panel/internal/topology/contract"
)

// PersonalSourceGrant reads the private assignment for one direct Xray binding.
// The caller must use a Repeatable Read or Serializable transaction and verify
// the lease owner, version, source address and protocol in that same snapshot.
// The returned expiry includes the subscriber cutoff. This decision does not
// authorize ordinary subscription or Direct delivery.
func PersonalSourceGrant(ctx context.Context, tx personalsource.Tx, userID, bindingID, nodeID uuid.UUID, now time.Time) (productaccess.Assignment, error) {
	if tx == nil || userID == uuid.Nil || bindingID == uuid.Nil || nodeID == uuid.Nil || now.IsZero() {
		return productaccess.Assignment{}, ErrPersonalSourceDenied
	}

	graph := topology.NewReader(tx)
	pushed := catalog.NewPushed(tx)
	gates := NewGates(tx, GateSources{Bindings: pushed, Nodes: fleet.NewNodes(tx), Topology: graph})
	user, found, err := gates.store.membershipUser(ctx, userID, now)
	if err != nil {
		return productaccess.Assignment{}, err
	}
	if !found || user.XrayUuid == uuid.Nil || len(user.Groups) == 0 ||
		(user.ExpireAt != nil && !now.Before(*user.ExpireAt)) {
		return productaccess.Assignment{}, ErrPersonalSourceDenied
	}

	reach, err := gates.reachedAt(ctx, user.Groups, nodeID)
	if err != nil {
		return productaccess.Assignment{}, err
	}
	assignment, err := reach.personalSourceGrant(userID, bindingID, nodeID, user.Groups, now)
	if err != nil {
		return productaccess.Assignment{}, err
	}

	// Include legacy hops and direction nodes outside the product catalog's
	// entry check. The initial path serves only a standalone node.
	cascades, err := graph.CascadesUsingNode(ctx, nodeID)
	if err != nil {
		return productaccess.Assignment{}, fmt.Errorf("check personal source cascade references: %w", err)
	}
	if len(cascades) != 0 {
		return productaccess.Assignment{}, ErrPersonalSourceDenied
	}
	bindings, err := pushed.Bindings(ctx, nodeID)
	if err != nil {
		return productaccess.Assignment{}, fmt.Errorf("read personal source binding protocol: %w", err)
	}
	if !slices.ContainsFunc(bindings, func(b catalog.PushedBinding) bool {
		return b.ID == bindingID && personalSourceVLESS(b)
	}) {
		return productaccess.Assignment{}, ErrPersonalSourceDenied
	}
	if user.ExpireAt != nil && (assignment.ExpiresAt.IsZero() || user.ExpireAt.Before(assignment.ExpiresAt)) {
		assignment.ExpiresAt = *user.ExpireAt
	}
	return assignment, nil
}
