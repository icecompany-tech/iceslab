package nodes

import (
	"encoding/json"
	"slices"
	"strconv"

	"github.com/google/uuid"

	fleet "github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/contract"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/httpjson"
	provisioning "github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/contract"
	topology "github.com/icecompany-tech/iceslab/apps/panel/internal/topology/contract"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/views/geosets"
)

// Hiding names the cascade that keeps the node out of every subscription.
type Hiding struct {
	CascadeID   uuid.UUID `json:"cascadeId"`
	CascadeName string    `json:"cascadeName"`
}

// CascadeRef names a cascade the node stands in.
type CascadeRef struct {
	ID      uuid.UUID `json:"id"`
	Name    string    `json:"name"`
	Enabled bool      `json:"enabled"`
}

// EngineNeed is a core the cascades need from the node.
type EngineNeed struct {
	Engine   string       `json:"engine"`
	Cascades []CascadeRef `json:"cascades"`
}

// PublicNode is the common operator response returned by node reads and creation.
type PublicNode struct {
	ID                    uuid.UUID         `json:"id"`
	Name                  string            `json:"name"`
	Address               string            `json:"address"`
	Protocol              string            `json:"protocol"`
	CountryCode           *string           `json:"countryCode"`
	Status                string            `json:"status"`
	LastStatusChange      *string           `json:"lastStatusChange"`
	LastStatusMessage     *string           `json:"lastStatusMessage"`
	CertNotAfter          *string           `json:"certNotAfter"`
	AgentCanRotate        *bool             `json:"agentCanRotate"`
	CoreRestarts          json.RawMessage   `json:"coreRestarts"`
	CoreVersion           *string           `json:"coreVersion"`
	LastInboundSyncAt     *string           `json:"lastInboundSyncAt"`
	ConfigSync            ConfigSync        `json:"configSync"`
	LastInboundSyncError  json.RawMessage   `json:"lastInboundSyncError"`
	ChainStatus           json.RawMessage   `json:"chainStatus"`
	ChainSentAt           *string           `json:"chainSentAt"`
	ConsumptionMultiplier float64           `json:"consumptionMultiplier"`
	RegionID              *uuid.UUID        `json:"regionId"`
	MaxUsers              *int32            `json:"maxUsers"`
	Domain                *string           `json:"domain"`
	Hardening             json.RawMessage   `json:"hardening"`
	WarpEnabled           bool              `json:"warpEnabled"`
	SingboxEngine         bool              `json:"singboxEngine"`
	IntendedEngines       []string          `json:"intendedEngines"`
	PolicyID              *uuid.UUID        `json:"policyId"`
	DNS                   json.RawMessage   `json:"dns"`
	Cores                 any               `json:"cores"`
	CoreVersions          map[string]string `json:"coreVersions"`
	Engines               *[]string         `json:"engines,omitempty"`
	Geo                   json.RawMessage   `json:"geo"`
	HysteriaTLS           map[string]string `json:"hysteriaTls"`
	AwgProtocol           *int              `json:"awgProtocol"`
	CreatedAt             string            `json:"createdAt"`
	UpdatedAt             string            `json:"updatedAt"`
}

// Node includes the extra fields computed for list and detail reads.
type Node struct {
	PublicNode
	HiddenByCascade     *Hiding           `json:"hiddenByCascade"`
	CascadeNeedsEngines []EngineNeed      `json:"cascadeNeedsEngines"`
	GeoIntended         *geosets.Intended `json:"geoIntended"`
}

// fields are NODE_DTO_FIELDS (nodes.mapper.ts:243-257).
func fields() []string {
	return []string{
		"awgProtocol", "cores[].awgProtocol", "cores[].awgGenerations", "intendedEngines", "configSync", "coreVersions", "engines",
		"hiddenByCascade", "cascadeNeedsEngines", "cores[].reason", "geo", "geoIntended", "hysteriaTls", "cores[].tls",
	}
}

func engineNames() []string {
	return []string{"xray", "hysteria", "singbox", "amneziawg", "naive", "mieru", "mtproto"}
}

func nativeEngine(protocol string) string {
	switch protocol {
	case "shadowsocks":
		return "xray"
	case "tuic", "anytls", "shadowtls":
		return "singbox"
	}
	return protocol
}

// intendedEngines (node-engines.ts): the stored set in ENGINE_NAMES order, or for
// a row before the column the label's core and sing-box.
func intendedEngines(r fleet.NodeRow) []string {
	out := []string{}
	if len(r.IntendedEngines) > 0 {
		for _, e := range engineNames() {
			if slices.Contains(r.IntendedEngines, e) {
				out = append(out, e)
			}
		}
		return out
	}
	set := map[string]bool{}
	if r.Protocol != "none" {
		set[nativeEngine(r.Protocol)] = true
	}
	if r.SingboxEngine {
		set["singbox"] = true
	}
	for _, e := range engineNames() {
		if set[e] {
			out = append(out, e)
		}
	}
	return out
}

func raw(b []byte) json.RawMessage {
	if len(b) == 0 {
		return json.RawMessage("null")
	}
	return json.RawMessage(b)
}

// coresWithNeededBy is the cores report with neededBy on every row that names its
// engine (withNeededBy, node-core-gate.ts:385-399).
func coresWithNeededBy(stored []byte, counts map[string]int) any {
	var cores map[string]any
	if json.Unmarshal(stored, &cores) != nil || cores == nil {
		return nil
	}
	// The agent report never sets the panel's admission bit.
	delete(cores, "greApplyV1")
	delete(cores, "greMultiProtocolV1")
	facts := fleet.ParseCascadeCapability(stored)
	if topology.GREApplyAvailable(facts) {
		cores["greApplyV1"] = true
		if facts.GREMultiProtocolV1 {
			cores["greMultiProtocolV1"] = true
		}
	}
	rows, _ := cores["cores"].([]any)
	for _, row := range rows {
		c, ok := row.(map[string]any)
		if !ok {
			continue
		}
		engine, has := c["engine"]
		if !has {
			continue
		}
		name, _ := c["name"].(string)
		key := name + "|" + jsText(engine)
		c["neededBy"] = counts[key]
	}
	return cores
}

// jsText is a JSON value in a template string.
func jsText(v any) string {
	switch x := v.(type) {
	case string:
		return x
	case nil:
		return "null"
	case float64:
		return strconv.FormatFloat(x, 'f', -1, 64)
	case bool:
		return strconv.FormatBool(x)
	}
	return "[object Object]"
}

// coreVersions is readCoreVersions: the known components with a string value.
func coreVersions(stored []byte) map[string]string {
	out := map[string]string{}
	var v map[string]any
	if json.Unmarshal(stored, &v) != nil {
		return out
	}
	known := []string{"xray", "singbox", "hysteria", "amneziawg-module", "amneziawg-tools", "mtg", "mita", "caddy-naive"}
	for k, val := range v {
		if s, ok := val.(string); ok && slices.Contains(known, k) {
			out[k] = s
		}
	}
	return out
}

// hysteriaTLS is publicHysteriaTls: the intent, never the key; nil unless every
// field is a non-empty string.
func hysteriaTLS(stored []byte) map[string]string {
	var v map[string]any
	if json.Unmarshal(stored, &v) != nil || v == nil {
		return nil
	}
	for _, k := range []string{"certPem", "keyPem", "host", "certSha256", "createdAt"} {
		if s, ok := v[k].(string); !ok || s == "" {
			return nil
		}
	}
	return map[string]string{"certSha256": v["certSha256"].(string), "host": v["host"].(string), "createdAt": v["createdAt"].(string)}
}

// awgProtocol is reportedAwgProtocol: the generation on the installed amneziawg
// row, 1 or 3, else nil.
func awgProtocol(stored []byte) *int {
	var v struct {
		Cores []map[string]any `json:"cores"`
	}
	if json.Unmarshal(stored, &v) != nil {
		return nil
	}
	for _, c := range v.Cores {
		if c["name"] != "amneziawg" {
			continue
		}
		if e, has := c["engine"]; has && e != "amneziawg" {
			continue
		}
		if c["installed"] == false {
			continue
		}
		if g, ok := c["awgProtocol"].(float64); ok && (g == 1 || g == 3) {
			n := int(g)
			return &n
		}
		return nil
	}
	return nil
}

// ConfigSync is the last push acknowledged by the node relative to its desired revision.
type ConfigSync struct {
	LastInboundSyncAt *string `json:"lastInboundSyncAt"`
	ConfigChangedAt   string  `json:"configChangedAt"`
	Applied           bool    `json:"applied"`
	Online            bool    `json:"online"`
}

func configSync(node fleet.NodeRow, sync provisioning.NodeSync) ConfigSync {
	changed := node.CreatedAt
	if sync.ConfigChangedAt != nil {
		changed = *sync.ConfigChangedAt
	}
	out := ConfigSync{
		ConfigChangedAt: httpjson.ISO(changed),
		Applied:         sync.LastInboundSyncAt != nil && sync.Applied >= sync.Desired,
		Online:          node.Status == "online",
	}
	if sync.LastInboundSyncAt != nil {
		at := httpjson.ISO(*sync.LastInboundSyncAt)
		out.LastInboundSyncAt = &at
	}
	return out
}

func dto(r fleet.NodeRow, sync provisioning.NodeSync, policy *uuid.UUID, counts map[string]int) Node {
	intended := intendedEngines(r)
	config := configSync(r, sync)
	n := Node{PublicNode: PublicNode{
		ID: r.ID, Name: r.Name, Address: r.Address, Protocol: r.Protocol, CountryCode: r.CountryCode, Status: r.Status,
		LastStatusMessage: r.LastStatusMessage, CoreRestarts: raw(r.CoreRestarts), CoreVersion: r.CoreVersion,
		LastInboundSyncAt: config.LastInboundSyncAt, ConfigSync: config,
		LastInboundSyncError: raw(sync.LastError), ChainStatus: raw(r.ChainStatus),
		ConsumptionMultiplier: float64(r.ConsumptionMultiplierTenths) / 10, RegionID: r.RegionID, MaxUsers: r.MaxUsers,
		Domain: r.Domain, Hardening: raw(r.Hardening), WarpEnabled: r.WarpEnabled,
		SingboxEngine: slices.Contains(intended, "singbox"), IntendedEngines: intended, PolicyID: policy,
		DNS: raw(r.DNS), Cores: coresWithNeededBy(r.Cores, counts), CoreVersions: coreVersions(r.CoreVersions),
		Geo: raw(r.Geo), HysteriaTLS: hysteriaTLS(r.HysteriaTLS), AwgProtocol: awgProtocol(r.Cores),
		CreatedAt: httpjson.ISO(r.CreatedAt), UpdatedAt: httpjson.ISO(r.UpdatedAt),
	}, CascadeNeedsEngines: []EngineNeed{},
	}
	if r.LastStatusChange != nil {
		s := httpjson.ISO(*r.LastStatusChange)
		n.LastStatusChange = &s
	}
	if r.CertNotAfter != nil {
		s := httpjson.ISO(*r.CertNotAfter)
		can := !r.CertFromHandshake
		n.CertNotAfter, n.AgentCanRotate = &s, &can
	}
	if r.ChainSentAt != nil {
		s := httpjson.ISO(*r.ChainSentAt)
		n.ChainSentAt = &s
	}
	if e := fleet.ReportedEngines(r.Cores); e != nil {
		n.Engines = &e
	}
	return n
}

func needsOf(list []topology.EngineNeed) []EngineNeed {
	out := []EngineNeed{}
	for _, e := range list {
		refs := make([]CascadeRef, 0, len(e.Cascades))
		for _, c := range e.Cascades {
			refs = append(refs, CascadeRef{ID: c.ID, Name: c.Name, Enabled: c.Enabled})
		}
		out = append(out, EngineNeed{Engine: e.Engine, Cascades: refs})
	}
	return out
}

// CreatedNode projects a newly inserted row before the asynchronous sync runs.
func CreatedNode(row fleet.NodeRow) PublicNode {
	return dto(row, provisioning.NodeSync{}, nil, nil).PublicNode
}
