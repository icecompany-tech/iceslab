package contract

import "github.com/icecompany-tech/iceslab/apps/panel/internal/routing/entries"

// NodePolicyEntry reports the matchers accepted by the node renderers.
func NodePolicyEntry(raw string) string { return entries.NodePolicyEntry(raw) }
