package cascades

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"
	fleet "github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/contract"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/topology/cascades/input"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/topology/cascades/sqlcgen"
)

type greEntryOwnership interface {
	EntryRosterEpoch(context.Context, uuid.UUID) (string, bool, error)
}

func (w *Writer) enableStoredGRE(ctx context.Context, tx cascadeTx, q *sqlcgen.Queries, id uuid.UUID, in input.Update) error {
	gre, err := q.HasStoredGRE(ctx, id)
	if err != nil {
		return fmt.Errorf("check cascade underlay before enable: %w", err)
	}
	if !gre {
		return nil
	}
	parts, err := NewDBStore(tx).Parts(ctx, []uuid.UUID{id})
	if err != nil {
		return fmt.Errorf("read cascade before enabling GRE: %w", err)
	}
	row, err := q.CascadeByID(ctx, id)
	if err != nil {
		return fmt.Errorf("read GRE cascade before enable: %w", err)
	}
	req, err := updateRequest(id, cascadeUpdateRow{Mode: row.Mode, Enabled: row.Enabled, EntryPolicyID: row.EntryPolicyID, NextDirectionTag: row.NextDirectionTag}, parts[id], in)
	if err != nil {
		return fmt.Errorf("plan GRE enable: %w", err)
	}
	if err := w.deps.Gates.Validate(ctx, tx, req); err != nil {
		return fmt.Errorf("validate GRE enable: %w", err)
	}
	return syncTopologyGRE(ctx, tx, q, req, nil)
}

// Check the constraints of the R1 drawing and its inbound delivery before
// registering the GRE allocation. The ordinary renderer and delivery worker
// recheck their own constraints because these facts can change after commit.
func checkGREActivation(ctx context.Context, tx cascadeTx, q *sqlcgen.Queries, req TopologyMaterialRequest, leg legPlan) error {
	pair := leg.key.pair
	fields := map[string]any{"underlay": "gre", "fromNodeId": pair.from, "toNodeId": pair.to}
	scope := grePolicyScope{cascade: req.CascadeID, direction: req.DirectionPlans[0].ID, pair: pair,
		entryProtocol: materialString(entryPosition(req).EntryProtocol), entryPolicy: req.EntryPolicyID}
	if err := checkGREPolicies(ctx, q, scope, fields); err != nil {
		return err
	}
	transport := fleet.NewUserTransport(fleet.NewNodes(tx))
	defer transport.CloseIdleConnections()
	if leg.cell != "shadowsocks" {
		if err := greRenewalCapabilities(ctx, transport, pair.from, pair.to, leg.cell); err != nil {
			fields["linkProtocol"] = leg.cell
			return capabilityRefusal(409, "GRE_PROTOCOL_NOT_ON_NODE", "Both agents must confirm GRE multiprotocol support over mTLS.", fields)
		}
	}
	return checkGREInboundOwnership(ctx, transport, pair, fields)
}

type grePolicyScope struct {
	cascade, direction uuid.UUID
	pair               nodePair
	entryProtocol      string
	entryPolicy        *uuid.UUID
}

func checkGREPolicies(ctx context.Context, q *sqlcgen.Queries, scope grePolicyScope, fields map[string]any) error {
	if err := checkGRERequiredPolicies(ctx, q, scope.pair, scope.entryProtocol, scope.entryPolicy, fields); err != nil {
		return err
	}
	userPolicy, err := q.HasGREUserPolicy(ctx, sqlcgen.HasGREUserPolicyParams{
		EntryNodeID: scope.pair.from, ExitNodeID: scope.pair.to, CascadeID: scope.cascade, DirectionID: scope.direction,
		EntryProtocol: scope.entryProtocol,
	})
	if err != nil {
		return fmt.Errorf("read GRE user policy grants: %w", err)
	}
	if userPolicy {
		return capabilityRefusal(409, "GRE_POLICY_UNSUPPORTED", "GRE R1 cannot serve users with route policies granted for this cascade.", fields)
	}
	return nil
}

func checkGRERequiredPolicies(ctx context.Context, q *sqlcgen.Queries, pair nodePair, entryProtocol string, entryPolicy *uuid.UUID, fields map[string]any) error {
	if entryProtocol == "amneziawg" {
		return capabilityRefusal(409, "GRE_TPROXY_UNSUPPORTED", "GRE R1 cannot use a transparent AmneziaWG entry.", fields)
	}
	if entryPolicy != nil {
		return greEntryPolicyRefusal(fields)
	}
	nodeRules, err := q.HasGRENodeRules(ctx, sqlcgen.HasGRENodeRulesParams{EntryNodeID: pair.from, ExitNodeID: pair.to})
	if err != nil {
		return fmt.Errorf("read GRE node policies: %w", err)
	}
	if nodeRules {
		return capabilityRefusal(409, "GRE_POLICY_UNSUPPORTED", "GRE R1 cannot render the endpoint nodes' assigned route rules.", fields)
	}
	return nil
}

func greEntryPolicyRefusal(fields map[string]any) error {
	return capabilityRefusal(409, "GRE_POLICY_UNSUPPORTED", "GRE R1 cannot use an assigned cascade entry policy.", fields)
}

func checkGREInboundOwnership(ctx context.Context, transport greEntryOwnership, pair nodePair, fields map[string]any) error {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	// ApplyInbounds checks ownership on both target nodes, including the exit.
	for _, node := range []uuid.UUID{pair.from, pair.to} {
		_, owned, err := transport.EntryRosterEpoch(ctx, node)
		if err != nil {
			fields["nodeId"] = node
			return capabilityRefusal(409, "GRE_ENTRY_OWNERSHIP_UNCONFIRMED", "Could not confirm inbound ownership with the registered GRE agent.", fields)
		}
		if owned {
			fields["nodeId"] = node
			return capabilityRefusal(409, "GRE_ENTRY_OWNED", "A GRE agent already owns a native entry drawing. Hand it back before enabling GRE.", fields)
		}
	}
	return nil
}
