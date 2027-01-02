package cascades

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/topology/cascades/sqlcgen"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/topology/contract/linkmaterial"
)

const (
	tunnelPortBase = 27000
	maxTunnelIndex = 999
)

type savedTunnel struct {
	id          uuid.UUID
	pair        nodePair
	index, port int
	config      []byte
}

// tunnelChanges keeps stable pairs at their old indexes and picks up obsolete
// or malformed rows for deletion before new indexes can be used.
func tunnelChanges(plans []legPlan, existing []savedTunnel) (missing []nodePair, dropped []uuid.UUID) {
	wanted := make(map[nodePair]bool)
	for _, p := range plans {
		if p.awg {
			wanted[p.key.pair] = true
		}
	}
	for _, t := range existing {
		cred := linkmaterial.ParseTunnelCred(t.config)
		if !wanted[t.pair] || t.index < 0 || t.index > maxTunnelIndex || t.port != tunnelPortBase+t.index ||
			cred == nil || cred.From.PublicKey == "" || cred.From.PrivateKey == "" || cred.To.PublicKey == "" || cred.To.PrivateKey == "" {
			dropped = append(dropped, t.id)
		} else {
			delete(wanted, t.pair)
		}
	}
	for _, p := range plans {
		if p.awg && wanted[p.key.pair] {
			missing = append(missing, p.key.pair)
			delete(wanted, p.key.pair)
		}
	}
	return missing, dropped
}

func freeTunnelIndexes(used map[int]bool, count int) ([]int, error) {
	out := make([]int, 0, min(maxTunnelIndex+1, count))
	for i := 0; i <= maxTunnelIndex && len(out) < count; i++ {
		if !used[i] {
			out = append(out, i)
		}
	}
	if len(out) != count {
		return nil, errors.New("no free cascade tunnel indexes")
	}
	return out, nil
}

func issueTunnelMaterials(ctx context.Context, q *sqlcgen.Queries, id uuid.UUID, plans []legPlan) ([]TunnelMaterial, []uuid.UUID, error) {
	existing, err := readTunnels(ctx, q, id)
	if err != nil {
		return nil, nil, err
	}
	missing, dropped := tunnelChanges(plans, existing)
	if len(missing) == 0 {
		return nil, dropped, nil
	}

	// Share Fastify's transaction lock. Its allocation and ours both use the
	// first free index across all cascades.
	if err := q.LockTunnelIndexes(ctx); err != nil {
		return nil, nil, fmt.Errorf("lock cascade tunnel indexes: %w", err)
	}
	occupied, err := q.UsedTunnelIndexes(ctx, dropped)
	if err != nil {
		return nil, nil, fmt.Errorf("read occupied tunnel indexes: %w", err)
	}
	used := make(map[int]bool, len(occupied))
	for _, index := range occupied {
		used[int(index)] = true
	}
	indexes, err := freeTunnelIndexes(used, len(missing))
	if err != nil {
		return nil, nil, err
	}
	out := make([]TunnelMaterial, 0, len(missing))
	for i, p := range missing {
		cred, err := linkmaterial.NewTunnelCred()
		if err != nil {
			return nil, nil, fmt.Errorf("issue cascade tunnel: %w", err)
		}
		raw, err := json.Marshal(cred)
		if err != nil {
			return nil, nil, fmt.Errorf("encode cascade tunnel: %w", err)
		}
		out = append(out, TunnelMaterial{
			FromNodeID: p.from, ToNodeID: p.to, Index: indexes[i], Port: tunnelPortBase + indexes[i], Config: raw,
		})
	}
	return out, dropped, nil
}

func readTunnels(ctx context.Context, q *sqlcgen.Queries, id uuid.UUID) ([]savedTunnel, error) {
	rows, err := q.MaterialTunnels(ctx, id)
	if err != nil {
		return nil, fmt.Errorf("read cascade tunnels: %w", err)
	}
	saved := make([]savedTunnel, 0, len(rows))
	for _, row := range rows {
		saved = append(saved, savedTunnel{id: row.ID, pair: nodePair{row.FromNodeID, row.ToNodeID}, index: int(row.Index), port: int(row.Port), config: row.Config})
	}
	return saved, nil
}
