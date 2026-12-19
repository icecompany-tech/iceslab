package cascades

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/google/uuid"
	fleet "github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/contract"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/topology/cascades/sqlcgen"
	wire "github.com/icecompany-tech/iceslab/packages/contract"
)

// GREProofPlane is the production transport for the pinned PANELв†’NODE protocol.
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

func (w *Writer) startPendingGRE(ctx context.Context, transport GREProofPlane, link uuid.UUID) (startErr error) {
	q := sqlcgen.New(w.db)
	row, err := q.FindGREAllocation(ctx, link)
	if err != nil {
		return fmt.Errorf("read GRE allocation before start: %w", err)
	}
	a := greAllocation(row)
	if a.Withdrawn {
		return nil // a pending attempt still needs its remove barrier
	}
	previous, err := readGREStartState(ctx, q, a.LinkID)
	if err != nil || previous.ID != uuid.Nil && (previous.Phase != wire.GRERemoved || a.Revision <= previous.Revision) {
		return err
	}
	retry := previous.InitialRetry != nil && previous.InitialRetry.Revision == a.Revision
	if retry {
		defer func() {
			if startErr != nil {
				startErr = errors.Join(startErr, w.cancelGREInitialRetry(ctx, a, previous))
			}
		}()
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
	if retry {
		ownership, ok := transport.(greEntryOwnership)
		if !ok {
			return ErrGREMaterialChanged
		}
		if err := checkGREInboundOwnership(ctx, ownership, pair, map[string]any{"underlay": "gre"}); err != nil {
			return err
		}
	}
	generations, _, err := observeGREPair(ctx, transport, a.From, a.To)
	if err != nil {
		return err
	}
	if retry && generations != previous.Generations {
		return ErrGREMaterialChanged
	}
	attempt := uuid.New()
	now := time.Now().UTC()
	_, err = w.editGREAttemptTx(ctx, link, now, func(ctx context.Context, tx cascadeTx, q *sqlcgen.Queries, current GREAllocation, s *greAttemptState) error {
		if s.ID != uuid.Nil && s.Phase != wire.GRERemoved {
			return nil // another worker claimed it first
		}
		if retry {
			if s.ID != previous.ID || s.Revision != previous.Revision || s.InitialRetry == nil ||
				s.InitialRetry.Revision != current.Revision || current != a || s.Generations != generations {
				return ErrGREMaterialChanged
			}
			eligible, err := checkGREInitialRetryPlan(ctx, tx, q, current, *s)
			if err != nil {
				return err
			}
			if !eligible {
				return ErrGREMaterialChanged
			}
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
		if retry {
			s.InitialRetry = previous.InitialRetry
		}
		return nil
	})
	return err
}

func readGREStartState(ctx context.Context, q *sqlcgen.Queries, link uuid.UUID) (greAttemptState, error) {
	var state greAttemptState
	raw, err := q.ReadGREAttempt(ctx, link)
	if cascadeNoRows(err) {
		return state, nil
	}
	if err != nil {
		return state, fmt.Errorf("read GRE attempt before start: %w", err)
	}
	if err := json.Unmarshal(raw, &state); err != nil {
		return state, fmt.Errorf("decode GRE attempt before start: %w", err)
	}
	if state.ID == uuid.Nil {
		return state, ErrGREMaterialChanged
	}
	return state, nil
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
