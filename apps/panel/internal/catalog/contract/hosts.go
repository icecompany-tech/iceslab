// Package contract is what Catalog gives the contexts above it (codex, rule 13): the
// stable part, it only grows (rule 21).
package contract

import (
	"context"
	"time"

	"github.com/google/uuid"
)

// Host is a stored host with the binding and profile it stands on: their link stamps
// say when the link a client holds last changed (A-122).
type Host struct {
	ID                  uuid.UUID
	BindingID           uuid.UUID
	Remark              string
	Priority            int32
	Enabled             bool
	AddressOverride     *string
	PortOverride        *int32
	SniOverride         *string
	HostHeaderOverride  *string
	PathOverride        *string
	FingerprintOverride *string
	Alpn                []string
	AllowInsecure       bool
	SecurityLayer       string
	DisableForFormats   []string
	ServerDescription   *string
	IsHidden            bool
	CreatedAt           time.Time
	UpdatedAt           time.Time
	LinkChangedAt       time.Time
	NodeID              uuid.UUID
	ProfileID           uuid.UUID
	BindingLinkChanged  time.Time
	ProfileLinkChanged  time.Time
}

// HostFilter narrows the hosts: by binding, profile, node or one host. Nil is any.
type HostFilter struct {
	BindingID, ProfileID, NodeID, HostID *uuid.UUID
}

// Hosts reads the hosts by priority, binding, creation time and ID.
type Hosts struct{ store *store }

// List gives the hosts the filter lets through.
func (h *Hosts) List(ctx context.Context, f HostFilter) ([]Host, error) {
	return h.store.hosts(ctx, f)
}
