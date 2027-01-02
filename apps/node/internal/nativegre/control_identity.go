package nativegre

import "github.com/google/uuid"

// MatchesLocalEndpoint checks the identity of a configured control's executor.
func (c *Control) MatchesLocalEndpoint(nodeID, generation uuid.UUID) bool {
	return c.Configured() && c.executor.local.NodeID == nodeID && c.executor.local.Generation == generation
}
