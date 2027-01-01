package contract

import (
	"context"
	"encoding/json"
	"strings"

	wire "github.com/icecompany-tech/iceslab/packages/contract"
)

type profileLifetimeKey struct{}

// A River job ends at ACK. Its profile monitor must instead end with
// the membership worker, the authenticated connection or supersession.
func WithProfileLifetime(ctx context.Context) context.Context {
	return context.WithValue(ctx, profileLifetimeKey{}, ctx)
}

func grantsChainProfile(d wire.EntryDrawing) bool {
	var rules []struct{ OutboundTag string }
	if json.Unmarshal(d.RoutingRules, &rules) != nil {
		return true
	}
	for _, r := range rules {
		if strings.HasPrefix(r.OutboundTag, "cascade-link-out-chain-d") && strings.Contains(r.OutboundTag, "-p") {
			return true
		}
	}
	return false
}
