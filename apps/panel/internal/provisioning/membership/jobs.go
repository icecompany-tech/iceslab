// Package membership delivers the current subscriber membership to registered nodes.
package membership

import "github.com/google/uuid"

const queueName = "memberships"
const schemaName = "panel"

type Changed struct {
	UserID uuid.UUID `json:"userId"`
	// A scheduling hint only. Node jobs always read authoritative credentials.
	CredentialsChanged bool `json:"credentialsChanged,omitempty"`
}

func (Changed) Kind() string { return "membership_reconcile" }

type NodeChange struct {
	UserID uuid.UUID `json:"userId"`
	NodeID uuid.UUID `json:"nodeId"`
}

func (NodeChange) Kind() string { return "membership_node" }

// entryRosterSweep discovers native entries in the panel. Each network probe
// gets its own job and runs outside the ordinary subscriber delivery queue.
type entryRosterSweep struct{}

func (entryRosterSweep) Kind() string { return "membership_entry_roster_sweep" }

type entryRosterProbe struct {
	NodeID uuid.UUID `json:"nodeId"`
}

func (entryRosterProbe) Kind() string { return "membership_entry_roster_probe" }

// entryRestore is valid only for one owned roster generation. Ordinary
// membership jobs have no authority to stand in for this recovery.
type entryRestore struct {
	NodeID uuid.UUID `json:"nodeId"`
	UserID uuid.UUID `json:"userId"`
	Epoch  string    `json:"epoch"`
}

func (entryRestore) Kind() string { return "membership_entry_restore" }
