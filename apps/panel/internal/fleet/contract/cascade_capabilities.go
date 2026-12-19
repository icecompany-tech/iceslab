package contract

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/google/uuid"
)

// CascadeCapability projects the facts needed to admit a cascade on a node.
// Engines is nil when the inventory is absent or cannot name every engine.
type CascadeCapability struct {
	Name               string
	Engines            []string
	ChainEngine        string
	ChainKnown         bool
	ChainRunning       bool
	XrayVersion        string
	AWGMissing         bool
	GRETunnelV1        bool
	GREApplyV1         bool
	GRERenewalV1       bool
	GREMultiProtocolV1 bool
}

// CascadeCapabilities should be read through the transaction that locked the
// live nodes, so all the facts agree with the pending topology write.
func (n *Nodes) CascadeCapabilities(ctx context.Context, ids []uuid.UUID) (map[uuid.UUID]CascadeCapability, error) {
	rows, err := n.store.queries.NodeCascadeCapabilities(ctx, ids)
	if err != nil {
		return nil, fmt.Errorf("cascade node capabilities: %w", err)
	}
	facts := make(map[uuid.UUID]CascadeCapability, len(rows))
	for _, row := range rows {
		facts[row.ID] = cascadeCapability(row.Name, row.Cores, row.ChainStatus)
	}
	return facts, nil
}

func cascadeCapability(name string, cores, chainStatus []byte) CascadeCapability {
	f := CascadeCapability{Name: name, Engines: engines(cores)}
	var chain *struct {
		Running bool `json:"running"`
	}
	if json.Unmarshal(chainStatus, &chain) == nil && chain != nil {
		f.ChainKnown, f.ChainRunning = true, chain.Running
	}
	var report struct {
		GRETunnelV1        bool   `json:"greTunnelV1"`
		GREApplyV1         bool   `json:"greApplyV1"`
		GRERenewalV1       bool   `json:"greRenewalV1"`
		GREMultiProtocolV1 bool   `json:"greMultiProtocolV1"`
		ChainEngine        string `json:"chainEngine"`
		Cores              []struct {
			Name      string  `json:"name"`
			Engine    *string `json:"engine"`
			Version   string  `json:"version"`
			Installed *bool   `json:"installed"`
		} `json:"cores"`
	}
	if json.Unmarshal(cores, &report) != nil {
		return f
	}
	f.ChainEngine = report.ChainEngine
	f.GRETunnelV1 = report.GRETunnelV1
	f.GREApplyV1 = report.GRETunnelV1 && report.GREApplyV1
	f.GRERenewalV1 = f.GREApplyV1 && report.GRERenewalV1
	f.GREMultiProtocolV1 = f.GRERenewalV1 && report.GREMultiProtocolV1
	var xrayKnown, hasAWG, hasUsableAWG bool
	for _, core := range report.Cores {
		if !xrayKnown && ((core.Engine != nil && *core.Engine == "xray") || (core.Engine == nil && core.Name == "xray")) {
			f.XrayVersion, xrayKnown = core.Version, true
		}
		if core.Engine != nil && *core.Engine == "amneziawg" {
			hasAWG = true
			hasUsableAWG = hasUsableAWG || core.Installed == nil || *core.Installed
		}
	}
	f.AWGMissing = hasAWG && !hasUsableAWG
	return f
}

// ParseCascadeCapability decodes the same capability facts used by topology.
func ParseCascadeCapability(cores []byte) CascadeCapability {
	return cascadeCapability("", cores, nil)
}
