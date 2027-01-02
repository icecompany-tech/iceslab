package snapshot

import (
	"context"
	"fmt"
	"strings"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/snapshot/sqlcgen"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/pgconv"
)

// Each relation has its own bounded wire record. A large fleet or a restricted
// squad with thousands of rows never needs to fit its entire ACL on one line.
type CascadeRecord struct {
	Type      string `json:"type"`
	CascadeID string `json:"cascadeId,omitempty"`
	SquadID   string `json:"squadId,omitempty"`
	ExitKey   string `json:"exitKey,omitempty"`
	Name      string `json:"name,omitempty"`
	Shape     string `json:"shape,omitempty"`
	Tag       int    `json:"tag,omitempty"`
	Auto      bool   `json:"auto,omitempty"`
	Gre       bool   `json:"gre,omitempty"`
}

func (r CascadeRecord) valid() bool {
	switch r.Type {
	case "plan":
		return r.CascadeID != "" && (r.Shape == "chain" || r.Shape == "balancer" || r.Shape == "directions")
	case "exit":
		return r.CascadeID != "" && r.ExitKey != ""
	case "allow", "off":
		return r.CascadeID != "" && r.SquadID != ""
	case "policy":
		return r.SquadID != ""
	default:
		return false
	}
}

func ReadCascadeRecords(ctx context.Context, db sqlcgen.DBTX, hosts []DirectHost) ([]CascadeRecord, error) {
	referenced := make(map[string]bool)
	for _, h := range hosts {
		if h.ChainGate != "" {
			referenced[h.ChainGate] = true
		}
		if h.CascadeID != "" {
			referenced[h.CascadeID] = true
		}
		if h.Extra != nil && h.Extra.EntryCascadeID != "" {
			referenced[h.Extra.EntryCascadeID] = true
		}
	}
	out := []CascadeRecord{}
	if len(referenced) == 0 {
		return out, nil
	}
	q := sqlcgen.New(db)
	plans, err := q.SubscriptionCascadePlans(ctx)
	if err != nil {
		return nil, fmt.Errorf("load cascade plans: %w", err)
	}
	names := make(map[string]string)
	allGRE := true
	for _, p := range plans {
		id := pgconv.UUID(p.ID)
		if !referenced[id] {
			continue
		}
		names[id] = p.Name
		allGRE = allGRE && p.Gre
		out = append(out, CascadeRecord{Type: "plan", CascadeID: id, Name: p.Name, Shape: p.Shape, Auto: p.AutoProfile, Gre: p.Gre})
	}
	if len(names) != len(referenced) {
		return nil, fmt.Errorf("cascade entry without active plan")
	}
	exits, err := q.SubscriptionCascadeExits(ctx)
	if err != nil {
		return nil, fmt.Errorf("load cascade exits: %w", err)
	}
	for _, e := range exits {
		id := pgconv.UUID(e.CascadeID)
		name, ok := names[id]
		if !ok {
			continue
		}
		label := name + " → " + e.ExitName
		if flag := countryFlag(e.Country); flag != "" {
			label = flag + " " + name + " → " + strings.ToUpper(e.Country)
		}
		out = append(out, CascadeRecord{Type: "exit", CascadeID: id, ExitKey: pgconv.UUID(e.ExitKey), Tag: int(e.Tag), Name: label})
	}
	access, err := q.SubscriptionCascadeAccess(ctx)
	if err != nil {
		return nil, fmt.Errorf("load cascade access: %w", err)
	}
	for _, a := range access {
		id := pgconv.UUID(a.CascadeID)
		if !referenced[id] {
			continue
		}
		kind := "allow"
		if a.SwitchedOff {
			kind = "off"
		}
		out = append(out, CascadeRecord{Type: kind, CascadeID: id, SquadID: pgconv.UUID(a.GroupID), ExitKey: a.ExitKey})
	}
	// The v1 reader does not know the GRE marker and would otherwise turn a
	// late global policy grant into a GRE policy tag. When this snapshot has
	// no non-GRE cascade, omit the global grant records at the source; the
	// plain GRE routes remain represented by the plan/access records above.
	if allGRE {
		return out, nil
	}
	policies, err := q.SubscriptionRoutePolicies(ctx)
	if err != nil {
		return nil, fmt.Errorf("load subscription route policies: %w", err)
	}
	for _, p := range policies {
		out = append(out, CascadeRecord{Type: "policy", SquadID: pgconv.UUID(p.GroupID), Tag: int(p.Ordinal), Name: p.Name})
	}
	return out, nil
}
