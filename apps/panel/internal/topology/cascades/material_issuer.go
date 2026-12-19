package cascades

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"

	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/topology/cascades/sqlcgen"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/topology/contract/linkmaterial"
)

// ErrSharedListenerCredentials means that several existing legs need the same
// single-credential listener but were configured with incompatible material.
var ErrSharedListenerCredentials = errors.New("cascade legs disagree on credentials for a shared listener")

// StoredMaterialIssuer preserves compatible credentials from a cascade's
// existing rows and issues material for the remaining legs.
type StoredMaterialIssuer struct{}

var _ MaterialIssuer = StoredMaterialIssuer{}

type receivingLeg struct {
	id   uuid.UUID
	port int
	cell string
}

func (p legPlan) receiver() receivingLeg {
	return receivingLeg{p.key.pair.to, p.port, p.cell}
}

func issueLinkMaterials(plans []legPlan, stored map[legKey]linkmaterial.LinkCred) ([]LinkMaterial, error) {
	// Find survivors before issuing anything. A new leg must agree with the
	// receiver already used by a surviving leg, regardless of request order.
	shared := make(map[receivingLeg]linkmaterial.LinkCred)
	reality := make(map[receivingLeg]linkmaterial.Reality)
	for _, p := range plans {
		old, ok := stored[p.key]
		if !ok || old.Port != p.port || old.Protocol != p.cell {
			continue
		}
		gre := linkmaterial.IsGRELinkCred(old)
		if gre != (p.greMTU > 0) || old.Underlay != "" && !gre {
			continue
		}
		receiver := p.receiver()
		if p.cell == "vless" && p.greMTU == 0 {
			if old.Reality != nil {
				if _, exists := reality[receiver]; !exists {
					r := *old.Reality
					r.ServerName, r.Dest = linkmaterial.RealityName, linkmaterial.RealityName+":443"
					reality[receiver] = r
				}
			}
			continue
		}
		if p.cell == "tuic" && p.congestion != "" {
			old.Congestion = p.congestion
		}
		// The renderer uses a single account and TLS pair for each non-VLESS
		// receiver. Refuse conflicting survivors before replacing any rows.
		if chosen, exists := shared[receiver]; exists && !reflect.DeepEqual(chosen, old) {
			return nil, ErrSharedListenerCredentials
		}
		shared[receiver] = old
	}

	out := make([]LinkMaterial, 0, len(plans))
	for _, p := range plans {
		var cred linkmaterial.LinkCred
		var err error
		receiver := p.receiver()
		if p.cell == "vless" && p.greMTU == 0 {
			r, exists := reality[receiver]
			if !exists {
				r, err = linkmaterial.NewRealityReceiver()
				if err != nil {
					return nil, fmt.Errorf("issue cascade receiver: %w", err)
				}
				reality[receiver] = r
			}
			cred, err = issueVLESSLeg(p.port, r, stored[p.key])
		} else if saved, ok := shared[receiver]; ok {
			cred = saved
		} else {
			if p.greMTU > 0 {
				cred, err = linkmaterial.NewGRELinkCred(p.cell, p.port, p.congestion)
			} else {
				cred, err = linkmaterial.NewLinkCred(p.cell, p.port, p.congestion, nil)
			}
			shared[receiver] = cred
		}
		if err != nil {
			return nil, fmt.Errorf("issue cascade leg: %w", err)
		}
		raw, err := json.Marshal(cred)
		if err != nil {
			return nil, fmt.Errorf("encode cascade leg: %w", err)
		}
		out = append(out, LinkMaterial{
			FromNodeID: p.key.pair.from, ToNodeID: p.key.pair.to, DirectionTag: p.key.tag,
			Protocol: p.cell, Port: p.port, Config: raw,
		})
	}
	return out, nil
}

func issueVLESSLeg(port int, receiver linkmaterial.Reality, old linkmaterial.LinkCred) (linkmaterial.LinkCred, error) {
	if old.Protocol != "vless" || old.Port != port || old.Underlay != "" || old.TLS != nil {
		cred, err := linkmaterial.NewLinkCred("vless", port, "", &receiver)
		if err != nil {
			return linkmaterial.LinkCred{}, fmt.Errorf("issue VLESS material: %w", err)
		}
		return cred, nil
	}
	if old.Reality == nil {
		receiver.ShortID = linkmaterial.NewShortID()
	} else {
		receiver.ShortID = old.Reality.ShortID
	}
	old.Reality = &receiver
	return old, nil
}

func issueHopMaterials(plans []legacyLeg, old map[nodePair]linkmaterial.LinkCred) ([]HopMaterial, error) {
	out := make([]HopMaterial, 0, len(plans))
	for _, p := range plans {
		cred := old[p.pair]
		if cred.Port != p.port || cred.Protocol != p.cell {
			next, err := linkmaterial.NewLinkCred(p.cell, p.port, "", nil)
			if err != nil {
				return nil, fmt.Errorf("issue legacy cascade leg: %w", err)
			}
			cred = next
		}
		raw, err := json.Marshal(cred)
		if err != nil {
			return nil, fmt.Errorf("encode legacy cascade leg: %w", err)
		}
		out = append(out, HopMaterial{NodeID: p.owner.NodeID, Position: p.owner.Position, Config: raw})
	}
	return out, nil
}

func readLinkMaterials(ctx context.Context, q *sqlcgen.Queries, id uuid.UUID) (map[legKey]linkmaterial.LinkCred, error) {
	rows, err := q.MaterialLinks(ctx, id)
	if err != nil {
		return nil, fmt.Errorf("read cascade links: %w", err)
	}
	out := make(map[legKey]linkmaterial.LinkCred, len(rows))
	for _, row := range rows {
		if cred := linkmaterial.ParseLinkCred(row.Config); usableLinkMaterial(cred) {
			out[legKey{nodePair{row.FromNodeID, row.ToNodeID}, int(row.DirectionTag)}] = *cred
		}
	}
	return out, nil
}

func readLegacyMaterials(ctx context.Context, q *sqlcgen.Queries, id uuid.UUID) (map[nodePair]linkmaterial.LinkCred, error) {
	rows, err := q.MaterialHops(ctx, id)
	if err != nil {
		return nil, fmt.Errorf("read cascade hops: %w", err)
	}
	out := make(map[nodePair]linkmaterial.LinkCred)
	for i, row := range rows {
		if int(row.Position) != i {
			return nil, errors.New("stored cascade hops have non-contiguous positions")
		}
		if i == 0 {
			continue
		}
		from, owner := rows[i-1], rows[i-1]
		if row.Mode == "balancer" {
			from, owner = rows[0], row
		}
		if cred := linkmaterial.ParseLinkCred(owner.LinkConfig); usableLinkMaterial(cred) {
			out[nodePair{from.NodeID, row.NodeID}] = *cred
		}
	}
	return out, nil
}

func usableLinkMaterial(cred *linkmaterial.LinkCred) bool {
	if cred == nil || !validCascadePort(cred.Port) {
		return false
	}
	switch cred.Protocol {
	case "vless":
		return cred.UUID != "" && (cred.Underlay == "" || linkmaterial.IsGRELinkCred(*cred))
	case "shadowsocks":
		return cred.Psk != "" && cred.Method != ""
	case "hy2":
		return cred.AuthPassword != "" && cred.ObfsPassword != ""
	case "tuic":
		return cred.UUID != "" && cred.Password != ""
	default:
		return false
	}
}
