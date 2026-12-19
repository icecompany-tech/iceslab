package cascades

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"time"

	"github.com/google/uuid"
	fleet "github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/contract"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/topology/cascades/sqlcgen"
	wire "github.com/icecompany-tech/iceslab/packages/contract"
)

// GREProofPlane is the production transport for the pinned PANEL→NODE protocol.
type GREProofPlane interface {
	GREControlPlane
	AdmitGREProof(context.Context, uuid.UUID, wire.GREProofBundle, time.Time) error
	GRECascadeCapabilities(context.Context, []uuid.UUID) (map[uuid.UUID]fleet.CascadeCapability, error)
}

// RunGRELinkWithProof uses only the production proof-capable mTLS transport.
func (w *Writer) RunGRELinkWithProof(ctx context.Context, transport GREProofPlane, link uuid.UUID) (GREProgress, error) {
	if w == nil || w.db == nil || transport == nil || link == uuid.Nil {
		return GREProgress{}, ErrInvalidWrite
	}
	if err := w.startPendingGRE(ctx, transport, link); err != nil {
		return GREProgress{}, err
	}
	return w.runGRELink(ctx, transport, link, GREProductionAdmitted, func() time.Time { return time.Now().UTC() })
}

func (w *Writer) startPendingGRE(ctx context.Context, transport GREProofPlane, link uuid.UUID) error {
	q := sqlcgen.New(w.db)
	row, err := q.FindGREAllocation(ctx, link)
	if err != nil {
		return fmt.Errorf("read GRE allocation before start: %w", err)
	}
	a := greAllocation(row)
	if a.Withdrawn {
		return nil // a pending attempt still needs its remove barrier
	}
	required, err := w.greStartRequired(ctx, q, a)
	if err != nil || !required {
		return err
	}
	facts, err := transport.GRECascadeCapabilities(ctx, []uuid.UUID{a.From, a.To})
	if err != nil {
		return fmt.Errorf("read GRE start capabilities: %w", err)
	}
	pair := nodePair{a.From, a.To}
	if !grePairCanApply(facts, pair, "shadowsocks") {
		return ErrGREMaterialChanged
	}
	protocol := "shadowsocks"
	if GREProductionAdmitted {
		protocol, err = desiredGRELinkProtocol(ctx, w.db, a)
		if err != nil {
			return err
		}
	}
	if !grePairCanApply(facts, pair, protocol) {
		return ErrGREMaterialChanged
	}
	if GREProductionAdmitted {
		cascade, err := q.CascadeByID(ctx, a.CascadeID)
		if err != nil {
			return fmt.Errorf("read planned GRE topology: %w", err)
		}
		if !cascade.Enabled || cascade.Mode != "chain" {
			return ErrGREMaterialChanged
		}
	}
	generations, _, err := observeGREPair(ctx, transport, a.From, a.To)
	if err != nil {
		return err
	}
	attempt := uuid.New()
	now := time.Now().UTC()
	_, err = w.editGREAttemptTx(ctx, link, now, func(ctx context.Context, tx cascadeTx, q *sqlcgen.Queries, current GREAllocation, s *greAttemptState) error {
		if s.ID != uuid.Nil && s.Phase != wire.GRERemoved {
			return nil // another worker claimed it first
		}
		if err := s.start(current, attempt, a.Revision, generations, now); err != nil {
			return err
		}
		if !GREProductionAdmitted {
			return nil
		}
		version, err := greHandoverTopology(ctx, tx, q, current)
		if err != nil {
			return err
		}
		if version.IsZero() {
			return ErrGREMaterialChanged
		}
		lockedProtocol, err := desiredGRELinkProtocol(ctx, tx, current)
		if err != nil {
			return err
		}
		if lockedProtocol != protocol {
			return ErrGREMaterialChanged
		}
		s.Protocol, s.TopologyVersion = protocol, version
		return nil
	})
	return err
}

func (w *Writer) greStartRequired(ctx context.Context, q *sqlcgen.Queries, a GREAllocation) (bool, error) {
	raw, err := q.ReadGREAttempt(ctx, a.LinkID)
	if cascadeNoRows(err) {
		return true, nil
	}
	if err != nil {
		return false, fmt.Errorf("read GRE attempt before start: %w", err)
	}
	var s greAttemptState
	if err := json.Unmarshal(raw, &s); err != nil {
		return false, fmt.Errorf("decode GRE attempt before start: %w", err)
	}
	return s.Phase == wire.GRERemoved && a.Revision > s.Revision, nil
}

// Older persisted attempts predate peer proof storage. Withdraw them rather
// than reconstructing receipts from local state or waiting for traffic expiry.
func (s greAttemptState) hasPreviousGREProofs(now time.Time) bool {
	if s.Phase != wire.GREProbe && s.Phase != wire.GREActivate {
		return true
	}
	left, leftErr := s.peerProof(0, now)
	right, rightErr := s.peerProof(1, now)
	return leftErr == nil && left != nil && rightErr == nil && right != nil
}

func (s greAttemptState) peerProof(side int, now time.Time) (*wire.GREPeerProof, error) {
	var ack *wire.GREACK
	var phase wire.GREPhase
	switch s.Phase {
	case wire.GREPrepare, wire.GRERemove, wire.GRERemoved, wire.GREActivated, wire.GREPrepared, wire.GREProbed:
		return nil, nil
	case wire.GREProbe:
		ack, phase = s.Prepared[1-side], wire.GREPrepared
	case wire.GREActivate:
		ack, phase = s.Probed[1-side], wire.GREProbed
	default:
		return nil, ErrGREMaterialChanged
	}
	if ack == nil || ack.GREIdentity != s.identity(1-side) || ack.Phase != phase ||
		ack.ExpiresAt == nil || !now.Before(*ack.ExpiresAt) {
		return nil, ErrGREMaterialChanged
	}
	material, err := s.Allocation.GREMaterials(ack.NodeID)
	if err != nil {
		return nil, fmt.Errorf("render GRE peer evidence: %w", err)
	}
	material.Revision = ack.Revision
	return &wire.GREPeerProof{Target: s.identity(side), ACK: *ack, Material: material}, nil
}

func admitGREDispatch(ctx context.Context, transport GREControlPlane, d GREDispatch) error {
	p, proofRequired := transport.(GREProofPlane)
	if d.Command == wire.GREPrepare || d.Command == wire.GRERemove {
		if proofRequired {
			entry := wire.GREIntentProof{Intent: d.Intent}
			if d.Command == wire.GRERemove {
				if d.Withdraws <= 0 {
					return ErrGREMaterialChanged
				}
				entry.Withdraws = strconv.FormatInt(d.Withdraws, 10)
			}
			bundle := wire.GREProofBundle{NodeID: d.NodeID, Generation: d.Generation, Intents: []wire.GREIntentProof{entry}}
			if err := p.AdmitGREProof(ctx, d.NodeID, bundle, d.Deadline); err != nil {
				return fmt.Errorf("admit GRE intent evidence: %w", err)
			}
		}
		if err := transport.AdmitGREIntent(ctx, d.NodeID, d.Intent, d.Deadline); err != nil {
			return fmt.Errorf("admit GRE intent: %w", err)
		}
	}
	if proofRequired && (d.Command == wire.GREProbe || d.Command == wire.GREActivate) {
		if d.PeerProof == nil {
			return ErrGREMaterialChanged
		}
		bundle := wire.GREProofBundle{NodeID: d.NodeID, Generation: d.Generation, Peers: []wire.GREPeerProof{*d.PeerProof}}
		if err := p.AdmitGREProof(ctx, d.NodeID, bundle, d.Deadline); err != nil {
			return fmt.Errorf("admit GRE peer evidence: %w", err)
		}
	}
	return nil
}
