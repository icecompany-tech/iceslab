package contract

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/google/uuid"

	catalog "github.com/icecompany-tech/iceslab/apps/panel/internal/catalog/contract"
	fleet "github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/contract"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/contract/sqlcgen"
	topology "github.com/icecompany-tech/iceslab/apps/panel/internal/topology/contract"
	wire "github.com/icecompany-tech/iceslab/packages/contract"
)

type MembershipAction string

const (
	MembershipAdd              MembershipAction = "add"
	MembershipRemove           MembershipAction = "remove"
	MembershipWaitFirstPush    MembershipAction = "wait-first-push"
	MembershipNeedsAWG         MembershipAction = "needs-awg"
	MembershipNeedsCascadePush MembershipAction = "needs-cascade-push"
)

// MembershipTarget describes one node. Add, when present, is the explicit
// scope that can safely be applied now. A nil Add calls for removing the user
// on that node, including while waiting for a first push or a cascade update.
// A preparation action remains pending even after the interim command succeeds.
type MembershipTarget struct {
	NodeID uuid.UUID
	Action MembershipAction
	Add    *wire.AddUserRequest
	// CascadeAdd is the prepared binding scope on a cascade entry. It may only
	// follow confirmation of the matching entry policy from the same snapshot.
	// Without that confirmation, Add stays nil and the interim command is remove.
	CascadeAdd *wire.AddUserRequest
	// AWGRequests are missing peer rows for eligible bindings with matching
	// pools. They grant no access until allocation and a fresh membership read.
	AWGRequests []AWGPeerRequest
	preparedAWG []AWGPeerRequest
}

// HasAWGPeer checks the post-allocation membership snapshot for the exact
// profile and pool, including prepared cascade entries awaiting policy ACK.
func (t *MembershipTarget) HasAWGPeer(req AWGPeerRequest) bool {
	return t != nil && (t.Add != nil || t.CascadeAdd != nil) && slices.Contains(t.preparedAWG, req)
}

// AWGPeerRequest names the profile and the canonical IPv4 pool that both
// the allocator and the served inbound use.
type AWGPeerRequest struct {
	ProfileID uuid.UUID
	Subnet    string
}

func desiredMembership(ctx context.Context, tx sqlcgen.DBTX, userID uuid.UUID, nodeID *uuid.UUID, at time.Time) ([]MembershipTarget, error) {
	nodes, err := fleet.NewNodes(tx).MembershipNodes(ctx, nodeID)
	if err != nil {
		return nil, fmt.Errorf("membership nodes: %w", err)
	}
	targets := make([]MembershipTarget, len(nodes))
	nodeIDs := make([]uuid.UUID, len(nodes))
	for i, n := range nodes {
		nodeIDs[i] = n.ID
		targets[i] = MembershipTarget{NodeID: n.ID, Action: MembershipRemove}
	}
	if len(nodes) == 0 {
		return targets, nil
	}
	pushed := catalog.NewPushed(tx)
	graph := topology.NewReader(tx)
	g := NewGates(tx, GateSources{Topology: graph, Bindings: pushed})
	q := g.store.queries
	u, found, err := g.store.membershipUser(ctx, userID, at)
	if err != nil {
		return nil, fmt.Errorf("membership subscriber: %w", err)
	}
	if !found || len(u.Groups) == 0 {
		return targets, nil
	}
	bindings, err := pushed.ServedOn(ctx, nodeIDs)
	if err != nil {
		return nil, fmt.Errorf("resolve membership bindings: %w", err)
	}
	grants, err := g.reachedBindings(ctx, u.Groups, bindings)
	if err != nil {
		return nil, err
	}
	idsByNode := membershipScopes(grants.forUser(userID, u.Groups, at))
	if len(idsByNode) == 0 {
		return targets, nil
	}
	reachedNodes := make([]uuid.UUID, 0, len(idsByNode))
	for node := range idsByNode {
		reachedNodes = append(reachedNodes, node)
	}
	entries, err := graph.MembershipCascadeEntries(ctx, reachedNodes)
	if err != nil {
		return nil, fmt.Errorf("membership cascade entries: %w", err)
	}
	cascade := make(map[uuid.UUID]bool, len(entries))
	for _, id := range entries {
		cascade[id] = true
	}
	awg := servedAWG(bindings)
	var ips map[uuid.UUID]string
	if len(awg) > 0 {
		rows, err := q.MembershipPeerIPs(ctx, userID)
		if err != nil {
			return nil, fmt.Errorf("membership peer addresses: %w", err)
		}
		ips = make(map[uuid.UUID]string, len(rows))
		for _, row := range rows {
			ips[row.ProfileID] = row.Ip
		}
	}
	base := membershipRequest(u)
	for i, n := range nodes {
		scope := idsByNode[n.ID]
		target := &targets[i]
		if len(scope) == 0 {
			continue // Remove even before the first push.
		}
		if !n.Configured {
			target.Action = MembershipWaitFirstPush
			continue
		}
		add, peers := preparedMembership(base, scope, awg[n.ID], ips)
		target.AWGRequests = peers.missing
		target.preparedAWG = peers.ready
		if cascade[n.ID] {
			target.CascadeAdd = add
			target.Action = MembershipNeedsCascadePush
		} else {
			target.Add = add
			target.Action = MembershipAdd
		}
		if !peers.complete {
			target.Action = MembershipNeedsAWG
		}
	}
	return targets, nil
}

// preparedMembership consumes this node's scoped binding set and supplies
// allocated peer addresses only for retained AWG generations. Never pass nil
// or an empty inbound list through to an agent as an add.
func preparedMembership(add wire.AddUserRequest, scope map[uuid.UUID]bool, awg membershipAWG, ips map[uuid.UUID]string) (*wire.AddUserRequest, membershipPeers) {
	peers := awg.retainPrepared(&add.Credentials, scope, ips)
	if len(scope) == 0 {
		return nil, peers
	}
	ids := make([]string, 0, len(scope))
	for id := range scope {
		ids = append(ids, id.String())
	}
	slices.Sort(ids)
	add.InboundIDs = &ids
	return &add, peers
}

// A subscriber receives the union of complete grants from their own squads.
func membershipScopes(grants map[uuid.UUID][]catalog.ServedBinding) map[uuid.UUID]map[uuid.UUID]bool {
	idsByNode := make(map[uuid.UUID]map[uuid.UUID]bool)
	for _, group := range grants {
		for _, b := range group {
			if idsByNode[b.NodeID] == nil {
				idsByNode[b.NodeID] = make(map[uuid.UUID]bool)
			}
			idsByNode[b.NodeID][b.ID] = true
		}
	}
	return idsByNode
}

func membershipRequest(u sqlcgen.MembershipUserRow) wire.AddUserRequest {
	id := u.XrayUuid.String()
	return wire.AddUserRequest{
		UserID: u.ID.String(), ShortID: u.ShortID, Username: u.Username,
		Credentials: wire.ProtocolCredentials{
			XrayUUID:           id,
			HysteriaPassword:   u.HysteriaPassword,
			NaivePassword:      u.NaivePassword,
			AmneziaWGPublicKey: u.AmneziawgPublicKey,
			TuicUUID:           id,
			TuicPassword:       kernel.DerivedProtocolPassword(id, "tuic"),
			AnytlsPassword:     kernel.DerivedProtocolPassword(id, "anytls"),
			ShadowtlsPassword:  kernel.DerivedProtocolPassword(id, "shadowtls"),
		},
	}
}
