package contract

import "github.com/icecompany-tech/iceslab/apps/panel/internal/routing/entries"

// NodePolicyEntry reports the matchers accepted by the node renderers.
func NodePolicyEntry(raw string) string { return entries.NodePolicyEntry(raw) }

// OperatorPolicyEntry classifies administrative input using the Fastify write contract.
func OperatorPolicyEntry(raw string) string { return entries.OperatorPolicyEntry(raw) }
