package app

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/catalog/bindings"
	catalog "github.com/icecompany-tech/iceslab/apps/panel/internal/catalog/contract"
	fleet "github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/contract"
)

// ProfileConnectTarget is the panel-side target selected for one enabled
// binding/host. It contains no credentials and is intentionally independent of
// the probe transport; a later service may turn it into a TCP/TLS probe.
type ProfileConnectTarget struct {
	BindingID uuid.UUID
	// BindingIDText is used by synthetic targets such as REALITY dest, whose
	// stable public identifier is not a database UUID.
	BindingIDText string
	HostID        *uuid.UUID
	HostRemark    string
	Protocol      string
	NodeName      string
	Endpoint      string
	Port          int32
	Probe         string
	SNI           *string
	Kind          string
}

// ProfileConnectProjection is the immutable read model needed by
// POST /api/profiles/:id/test-connect. It only reads panel data and never
// opens a socket.
type ProfileConnectProjection struct {
	ProfileID          uuid.UUID
	Protocol           string
	RealityDest        string
	RealityServerNames []string
	Targets            []ProfileConnectTarget
}

type profileConnectBindingReader interface {
	Bindings(context.Context, *uuid.UUID, *uuid.UUID) ([]bindings.Row, error)
}

type profileConnectProfileReader interface {
	List(context.Context, catalog.ProfileFilter) ([]catalog.Profile, error)
}

type profileConnectHostReader interface {
	List(context.Context, catalog.HostFilter) ([]catalog.Host, error)
}

type profileConnectNodeReader interface {
	LiveAddresses(context.Context, []uuid.UUID) (map[uuid.UUID]string, error)
	Names(context.Context, []uuid.UUID) (map[uuid.UUID]string, error)
}

type profileConnectProjection struct {
	bindings profileConnectBindingReader
	profiles profileConnectProfileReader
	hosts    profileConnectHostReader
	nodes    profileConnectNodeReader
}

func newProfileConnectProjection(pool *pgxpool.Pool) *profileConnectProjection {
	return &profileConnectProjection{
		bindings: bindings.NewDBStore(pool),
		profiles: catalog.NewProfiles(pool),
		hosts:    catalog.NewHosts(pool),
		nodes:    fleet.NewNodes(pool),
	}
}

// Projection returns enabled binding × enabled host targets in the same stable
// order as Fastify: binding port/id, then host priority/creation/id. Bindings
// on deleted nodes are omitted. A binding with no enabled hosts gets one
// synthetic Default target, preserving the old endpoint fallback.
func (p *profileConnectProjection) Projection(ctx context.Context, profileID uuid.UUID) (ProfileConnectProjection, error) {
	profiles, err := p.profiles.List(ctx, catalog.ProfileFilter{ProfileID: &profileID})
	if err != nil {
		return ProfileConnectProjection{}, fmt.Errorf("read profile for test-connect: %w", err)
	}
	if len(profiles) == 0 {
		return ProfileConnectProjection{}, ErrProfileConnectNotFound
	}
	profile := profiles[0]
	rows, err := p.bindings.Bindings(ctx, nil, &profileID)
	if err != nil {
		return ProfileConnectProjection{}, fmt.Errorf("read profile bindings for test-connect: %w", err)
	}
	hostRows, err := p.hosts.List(ctx, catalog.HostFilter{ProfileID: &profileID})
	if err != nil {
		return ProfileConnectProjection{}, fmt.Errorf("read profile hosts for test-connect: %w", err)
	}
	hostsByBinding := make(map[uuid.UUID][]catalog.Host)
	for _, h := range hostRows {
		if h.Enabled {
			hostsByBinding[h.BindingID] = append(hostsByBinding[h.BindingID], h)
		}
	}
	for id := range hostsByBinding {
		slices.SortStableFunc(hostsByBinding[id], func(a, b catalog.Host) int {
			if a.Priority != b.Priority {
				if a.Priority < b.Priority {
					return -1
				}
				return 1
			}
			if a.CreatedAt.Before(b.CreatedAt) {
				return -1
			}
			if a.CreatedAt.After(b.CreatedAt) {
				return 1
			}
			return compareUUID(a.ID, b.ID)
		})
	}

	slices.SortStableFunc(rows, func(a, b bindings.Row) int {
		if a.Port != b.Port {
			if a.Port < b.Port {
				return -1
			}
			return 1
		}
		return compareUUID(a.ID, b.ID)
	})

	serverNames, realityDest := realitySettings(profile.Config)
	if profile.Protocol != "xray" {
		realityDest = ""
	}
	nodeIDs := make([]uuid.UUID, 0, len(rows))
	seenNodes := make(map[uuid.UUID]struct{}, len(rows))
	for _, b := range rows {
		if b.Enabled {
			if _, ok := seenNodes[b.NodeID]; !ok {
				seenNodes[b.NodeID] = struct{}{}
				nodeIDs = append(nodeIDs, b.NodeID)
			}
		}
	}
	addresses, err := p.nodes.LiveAddresses(ctx, nodeIDs)
	if err != nil {
		return ProfileConnectProjection{}, fmt.Errorf("read live nodes for test-connect: %w", err)
	}
	names, err := p.nodes.Names(ctx, nodeIDs)
	if err != nil {
		return ProfileConnectProjection{}, fmt.Errorf("read node names for test-connect: %w", err)
	}
	result := ProfileConnectProjection{ProfileID: profileID, Protocol: profile.Protocol, RealityDest: realityDest, RealityServerNames: append([]string(nil), serverNames...)}
	for _, b := range rows {
		if !b.Enabled {
			continue
		}
		nodeAddress, live := addresses[b.NodeID]
		nodeName, named := names[b.NodeID]
		if !live || !named {
			continue
		}
		baseHost := hostFromAddress(nodeAddress)
		if b.PublicHost != nil {
			baseHost = *b.PublicHost
		}
		basePort := b.Port
		if b.PublicPort != nil {
			basePort = *b.PublicPort
		}
		hosts := hostsByBinding[b.ID]
		if len(hosts) == 0 {
			hosts = []catalog.Host{{Remark: "Default"}}
		}
		for _, h := range hosts {
			endpoint := baseHost
			if h.AddressOverride != nil {
				endpoint = *h.AddressOverride
			}
			port := basePort
			if h.PortOverride != nil {
				port = *h.PortOverride
			}
			var sni *string
			if h.SniOverride != nil {
				sni = h.SniOverride
			} else if isTLSProfile(profile.Protocol) && len(serverNames) > 0 {
				sni = &serverNames[0]
			} else if isTLSProfile(profile.Protocol) {
				sni = &endpoint
			}
			var hostID *uuid.UUID
			if h.ID != uuid.Nil {
				id := h.ID
				hostID = &id
			}
			result.Targets = append(result.Targets, ProfileConnectTarget{BindingID: b.ID, HostID: hostID, HostRemark: h.Remark, Protocol: profile.Protocol, NodeName: nodeName, Endpoint: endpoint, Port: port, SNI: sni, Kind: "endpoint"})
		}
	}
	if result.Targets == nil {
		result.Targets = []ProfileConnectTarget{}
	}
	return result, nil
}

func realitySettings(raw []byte) ([]string, string) {
	var fields map[string]json.RawMessage
	if len(raw) == 0 || json.Unmarshal(raw, &fields) != nil {
		return nil, ""
	}
	var names []string
	if value, ok := fields["realityServerNames"]; ok {
		if err := json.Unmarshal(value, &names); err != nil {
			names = nil
		}
	}
	var dest string
	if value, ok := fields["realityDest"]; ok {
		_ = json.Unmarshal(value, &dest)
	}
	return names, dest
}

func isTLSProfile(protocol string) bool { return protocol == "xray" || protocol == "naive" }

func hostFromAddress(address string) string {
	if strings.HasPrefix(address, "[") {
		if close := strings.IndexByte(address, ']'); close >= 0 {
			return address[:close+1]
		}
		return address
	}
	if strings.Count(address, ":") != 1 {
		return address
	}
	if idx := strings.IndexByte(address, ':'); idx >= 0 {
		return address[:idx]
	}
	return address
}

func compareUUID(a, b uuid.UUID) int {
	if a == b {
		return 0
	}
	if a.String() < b.String() {
		return -1
	}
	return 1
}
