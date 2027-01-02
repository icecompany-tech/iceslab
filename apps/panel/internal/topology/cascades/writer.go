package cascades

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/google/uuid"

	fleet "github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/contract"
	routing "github.com/icecompany-tech/iceslab/apps/panel/internal/routing/contract"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/topology/cascades/input"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/topology/cascades/sqlcgen"
)

var ErrInvalidWrite = errors.New("invalid cascade write")

// invalidCreateInput identifies operator input rejected before persistence.
// A malformed material result or a failed enqueue remains a server failure.
type invalidCreateInput struct{ cause error }

func (e *invalidCreateInput) Error() string { return e.cause.Error() }
func (e *invalidCreateInput) Unwrap() error { return e.cause }

const linkPortBase = 24000

func validCascadePort(port int) bool { return port >= 1 && port <= 65535 }

func validJSONConfig(raw []byte) bool {
	if len(raw) == 0 || !json.Valid(raw) {
		return false
	}
	var object map[string]any
	return json.Unmarshal(raw, &object) == nil && object != nil
}

func validateMaterials(materials TopologyMaterials) error {
	seen := make(map[string]struct{}, len(materials.Links))
	for _, link := range materials.Links {
		if link.FromNodeID == uuid.Nil || link.ToNodeID == uuid.Nil || link.FromNodeID == link.ToNodeID || link.DirectionTag < 1 || link.DirectionTag > input.MaxDirectionTag || !validCascadePort(link.Port) || !validJSONConfig(link.Config) {
			return ErrInvalidWrite
		}
		switch link.Protocol {
		case "vless", "shadowsocks", "hy2", "tuic":
		default:
			return fmt.Errorf("unsupported cascade material protocol %q", link.Protocol)
		}
		key := fmt.Sprintf("%s/%s/%d", link.FromNodeID, link.ToNodeID, link.DirectionTag)
		if _, ok := seen[key]; ok {
			return fmt.Errorf("duplicate cascade link material %s", key)
		}
		seen[key] = struct{}{}
	}
	seen = make(map[string]struct{}, len(materials.Tunnels))
	for _, tunnel := range materials.Tunnels {
		if tunnel.FromNodeID == uuid.Nil || tunnel.ToNodeID == uuid.Nil || tunnel.FromNodeID == tunnel.ToNodeID || tunnel.Index < 0 || !validCascadePort(tunnel.Port) || !validJSONConfig(tunnel.Config) {
			return ErrInvalidWrite
		}
		key := fmt.Sprintf("%s/%s", tunnel.FromNodeID, tunnel.ToNodeID)
		if _, ok := seen[key]; ok {
			return fmt.Errorf("duplicate cascade tunnel material %s", key)
		}
		seen[key] = struct{}{}
	}
	return nil
}

// Create stores the resolved directions, link material and sync jobs in the same
// transaction. A retry of a committed creation hits the unique cascade name.
func (w *Writer) Create(ctx context.Context, in input.Create) (uuid.UUID, error) {
	return w.create(ctx, in, nil)
}

// CreateAndRead reads the operator DTO before releasing the write transaction.
func (w *Writer) CreateAndRead(ctx context.Context, in input.Create) (Cascade, error) {
	var result Cascade
	if _, err := w.create(ctx, in, &result); err != nil {
		return Cascade{}, err
	}
	return result, nil
}

func (w *Writer) create(ctx context.Context, in input.Create, result *Cascade) (uuid.UUID, error) {
	if w == nil || w.db == nil || w.deps.Materials == nil || w.deps.Effects == nil || in.Name == "" {
		return uuid.Nil, ErrInvalidWrite
	}
	id := uuid.New()
	request, err := createTopology(id, in)
	if err != nil {
		return uuid.Nil, &invalidCreateInput{cause: err}
	}
	err = beginCascadeTx(ctx, w.db, func(tx cascadeTx) error {
		if err := w.deps.Gates.Validate(ctx, tx, request); err != nil {
			if errors.Is(err, ErrInvalidWrite) {
				return &invalidCreateInput{cause: err}
			}
			return fmt.Errorf("validate cascade topology: %w", err)
		}
		q := sqlcgen.New(tx)
		if err := insertTopology(ctx, q, request, in); err != nil {
			return err
		}
		materials, err := w.deps.Materials.Issue(ctx, tx, request)
		if err != nil {
			return fmt.Errorf("issue cascade material: %w", err)
		}
		if err := saveCreatedMaterials(ctx, q, request, materials); err != nil {
			return err
		}
		if err := syncTopologyGRE(ctx, tx, q, request, nil); err != nil {
			return err
		}
		for _, node := range topologyMembers(request) {
			if err := w.deps.Effects.EnqueueInboundSync(ctx, tx, node); err != nil {
				return fmt.Errorf("enqueue cascade sync: %w", err)
			}
		}
		if result != nil {
			created, err := New(NewDBStore(tx), fleet.NewNodes(tx), routing.RoutePolicies(tx)).Get(ctx, id)
			if err != nil {
				return fmt.Errorf("read created cascade: %w", err)
			}
			*result = created
		}
		return nil
	})
	if err != nil {
		return uuid.Nil, fmt.Errorf("create cascade: %w", err)
	}
	return id, nil
}

// UpdateFields changes only fields present in the request. Topology arrays are
// deliberately rejected here until the v4 reconciliation path can preserve
// direction identities and reissue material safely.
func (w *Writer) UpdateFields(ctx context.Context, id uuid.UUID, in input.Update) error {
	if w == nil || w.db == nil || id == uuid.Nil {
		return ErrInvalidWrite
	}
	if in.HopsSet || in.PositionsSet || in.DirectionsSet || len(in.Hops) > 0 || len(in.Positions) > 0 || len(in.Directions) > 0 {
		if in.PositionsSet != in.DirectionsSet {
			return fmt.Errorf("positions and directions must be updated together")
		}
		return w.updateTopology(ctx, id, in)
	}
	if err := beginCascadeTx(ctx, w.db, func(tx cascadeTx) error {
		q := sqlcgen.New(tx)
		if _, err := q.LockCascade(ctx, id); cascadeNoRows(err) {
			return ErrNoRow
		} else if err != nil {
			return fmt.Errorf("lock cascade: %w", err)
		}
		var members []uuid.UUID
		if in.EnabledSet && in.Enabled {
			var err error
			if GREProductionAdmitted {
				if err := w.enableStoredGRE(ctx, tx, q, id, in); err != nil {
					return err
				}
			}
			members, err = q.CascadeMemberIDs(ctx, id)
			if err != nil {
				return fmt.Errorf("read cascade members: %w", err)
			}
			if err := lockCascadeNodes(ctx, q, members); err != nil {
				return err
			}
			if err := checkCascadeExclusivity(ctx, q, id, members); err != nil {
				return err
			}
		}
		if in.EntryPolicySet {
			if GREProductionAdmitted && in.EntryPolicyID != nil {
				gre, err := q.HasStoredGRE(ctx, id)
				if err != nil {
					return fmt.Errorf("check cascade underlay before assigning entry policy: %w", err)
				}
				if gre {
					return greEntryPolicyRefusal(map[string]any{"underlay": "gre"})
				}
			}
			if err := checkEntryPolicy(ctx, q, in.EntryPolicyID); err != nil {
				return err
			}
		}
		nameSet := in.Name != ""
		if !nameSet && !in.EnabledSet && !in.ModeSet && !in.HideHopsFromSubSet && !in.AutoProfileSet && !in.EntryPolicySet {
			return nil
		}
		if err := q.UpdateCascadeFields(ctx, sqlcgen.UpdateCascadeFieldsParams{
			NameSet: nameSet, Name: in.Name,
			EnabledSet: in.EnabledSet, Enabled: in.Enabled,
			ModeSet: in.ModeSet, Mode: in.Mode,
			HideHopsFromSubSet: in.HideHopsFromSubSet, HideHopsFromSub: in.HideHopsFromSub,
			AutoProfileSet: in.AutoProfileSet, AutoProfile: in.AutoProfile,
			EntryPolicySet: in.EntryPolicySet, EntryPolicyID: in.EntryPolicyID,
			ID: id,
		}); err != nil {
			return fmt.Errorf("update cascade: %w", err)
		}
		if in.EnabledSet && !in.Enabled {
			if err := q.WithdrawCascadeGRE(ctx, id); err != nil {
				return fmt.Errorf("withdraw disabled cascade GRE links: %w", err)
			}
		}
		if w.deps.Effects == nil {
			return nil
		}
		if members == nil {
			var err error
			members, err = q.CascadeMemberIDs(ctx, id)
			if err != nil {
				return fmt.Errorf("read cascade members: %w", err)
			}
		}
		for _, node := range members {
			if err := w.deps.Effects.EnqueueInboundSync(ctx, tx, node); err != nil {
				return fmt.Errorf("enqueue cascade sync: %w", err)
			}
		}
		return nil
	}); err != nil {
		return fmt.Errorf("update cascade transaction: %w", err)
	}
	return nil
}
