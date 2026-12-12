package cascades

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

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

var cascadeMaterialProtocols = map[string]struct{}{
	"vless": {}, "shadowsocks": {}, "hy2": {}, "tuic": {},
}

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
		if _, ok := cascadeMaterialProtocols[link.Protocol]; !ok {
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
	err = pgx.BeginTxFunc(ctx, w.db, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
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
		if !in.PositionsSet || !in.DirectionsSet {
			return fmt.Errorf("positions and directions must be updated together")
		}
		return w.updateTopology(ctx, id, in)
	}
	return pgx.BeginTxFunc(ctx, w.db, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
		var locked uuid.UUID
		if err := tx.QueryRow(ctx, `SELECT id FROM cascades WHERE id=$1 FOR UPDATE`, id).Scan(&locked); errors.Is(err, pgx.ErrNoRows) {
			return ErrNoRow
		} else if err != nil {
			return fmt.Errorf("lock cascade: %w", err)
		}
		q := sqlcgen.New(tx)
		var members []uuid.UUID
		if in.EnabledSet && in.Enabled {
			var err error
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
			if err := checkEntryPolicy(ctx, q, in.EntryPolicyID); err != nil {
				return err
			}
		}
		sets := make([]string, 0, 5)
		args := []any{id}
		add := func(column string, value any) {
			args = append(args, value)
			sets = append(sets, fmt.Sprintf("%s=$%d", column, len(args)))
		}
		if in.Name != "" {
			add("name", in.Name)
		}
		if in.EnabledSet {
			add("enabled", in.Enabled)
		}
		if in.ModeSet {
			add("mode", in.Mode)
		}
		if in.HideHopsFromSubSet {
			add("hide_hops_from_sub", in.HideHopsFromSub)
		}
		if in.AutoProfileSet {
			add("auto_profile", in.AutoProfile)
		}
		if in.EntryPolicySet {
			add("entry_policy_id", in.EntryPolicyID)
		}
		if len(sets) == 0 {
			return nil
		}
		sets = append(sets, "updated_at=CURRENT_TIMESTAMP")
		if _, err := tx.Exec(ctx, `UPDATE cascades SET `+strings.Join(sets, ",")+` WHERE id=$1`, args...); err != nil {
			return fmt.Errorf("update cascade: %w", err)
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
	})
}
