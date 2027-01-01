//go:build linux

package server

import (
	"context"
	"encoding/hex"
	"net/http"
	"net/netip"
	"strconv"
	"time"

	ng "github.com/icecompany-tech/iceslab/apps/node/internal/nativegre"
)

// The veth lab models GRE resources. Require the real spent kernel gate,
// then let the normal mTLS inventory handler corroborate the retained
// identity against the recovered file journal. No active claim is synthesized.
func registerABClosedInventory(mux *http.ServeMux, cfg Config, gate *ng.LinuxNFTFence, p ng.FencePlan, ready bool) {
	o, tunnel := p.Owner, p.Tunnel
	payload := *cfg.Payload
	payload.NodeID = o.NodeID.String()
	cfg.Payload = &payload
	cfg.NativeGREInventory = func(ctx context.Context) (ng.NativeGREInventory, error) {
		if gate.CheckOpen(ctx, p) != ng.ErrNativeGREUnready || !time.Now().Before(p.ValidUntil.Truncate(time.Second)) {
			return ng.NativeGREInventory{}, ng.ErrNativeGREUnready
		}
		empty := func() ng.NativeGRELocalResources {
			return ng.NativeGRELocalResources{NodeID: o.NodeID, Tunnels: []ng.NativeGRETunnelClaim{}, Addresses: []netip.Addr{}, Routes: []netip.Prefix{}, Tables: []uint32{}, Priorities: []uint32{}, SNAT: []netip.Addr{}, AssignedSNAT: []netip.Addr{}}
		}
		resources, kept := empty(), empty()
		resources.Addresses = []netip.Addr{tunnel.LocalOuter}
		kept.Tunnels = []ng.NativeGRETunnelClaim{{LocalOuter: tunnel.LocalOuter, RemoteOuter: tunnel.RemoteOuter, Key: tunnel.Key}}
		kept.Addresses = []netip.Addr{tunnel.LocalInner.Addr()}
		kept.Routes = []netip.Prefix{p.Policies[0].Source}
		if p.Side == ng.ExitSide {
			kept.SNAT = []netip.Addr{p.Policies[0].SNAT}
			resources.AssignedSNAT = []netip.Addr{p.Policies[0].SNAT}
		}
		claim := ng.NativeGREManagedClaim{LinkID: o.LinkID, AttemptID: o.AttemptID, Revision: strconv.FormatUint(o.Revision, 10), PlanSHA256: hex.EncodeToString(o.Digest[:]), Resources: kept}
		return ng.NativeGREInventory{Schema: ng.NativeGREInventorySchema, NodeID: o.NodeID, Generation: o.Generation,
			ObservedAt: time.Now().UTC(), Revision: "100", NativeGREv1: ready, Resources: resources, Retained: []ng.NativeGREManagedClaim{claim}}, nil
	}
	mux.HandleFunc(ng.NativeGREInventoryPath, (&Server{cfg: cfg}).handleNativeGREInventory)
}
