package exitrights

import (
	"fmt"
	"time"

	"github.com/google/uuid"
)

// DedicatedOwner is derived from a locked user assignment, never from a
// client-supplied user or lease. The assignment ID is stable across retries.
type DedicatedOwner struct {
	Assignment, Product, User uuid.UUID
}

func (o DedicatedOwner) valid() bool {
	return o.Assignment != uuid.Nil && o.Product != uuid.Nil && o.User != uuid.Nil
}

func (o DedicatedOwner) operation() string { return "dedicated-node:" + o.Assignment.String() }

func (owner DedicatedOwner) request(version, productVersion int64, node uuid.UUID, ttl, quarantine time.Duration) LeaseRequest {
	product, user, target := owner.Product.String(), owner.User.String(), node.String()
	// An exclusive pool belongs to one specific assignment revision.
	pool := fmt.Sprintf("%s:%d:%d", owner.operation(), version, productVersion)
	return LeaseRequest{
		OperationKey: owner.operation(), TTL: ttl, Quarantine: quarantine,
		Request: Request{UserID: user, PoolID: pool, Product: product, Protocol: "xray", ACL: ACL{
			PersonalProducts: map[string]bool{product: true}, DedicatedNodeIDs: map[string]bool{target: true}}},
		Candidate: Candidate{PoolID: pool, NodeID: target, OwnerID: user, Scope: ScopeDedicated, Weight: 1, Capacity: 1},
	}
}
