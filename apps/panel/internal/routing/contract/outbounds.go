// Package contract is what Routing gives the contexts above it (codex, rule 13): the
// stable part, it only grows (rule 21).
package contract

import "github.com/icecompany-tech/iceslab/apps/panel/internal/routing/namedoutbounds"

// NamedOutbound is one foreign way out, as stored.
type NamedOutbound = namedoutbounds.Outbound

// CodeNamedOutboundNotFound is the refusal of an outbound id of nothing.
const CodeNamedOutboundNotFound = namedoutbounds.CodeNotFound
