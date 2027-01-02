package contract

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"
)

// NodeRow is a node as Fleet keeps it, the JSON columns as stored.
type NodeRow struct {
	ID                          uuid.UUID
	Name, Address, Protocol     string
	CountryCode                 *string
	Status                      string
	LastStatusChange            *time.Time
	LastStatusMessage           *string
	CertNotAfter                *time.Time
	CertFromHandshake           bool
	CoreRestarts                []byte
	CoreVersion                 *string
	ChainStatus                 []byte
	ChainSentAt                 *time.Time
	ConsumptionMultiplierTenths int32
	RegionID                    *uuid.UUID
	MaxUsers                    *int32
	Domain                      *string
	Hardening                   []byte
	WarpEnabled, SingboxEngine  bool
	IntendedEngines             []string
	DNS, Cores, CoreVersions    []byte
	Geo, HysteriaTLS            []byte
	CreatedAt, UpdatedAt        time.Time
}

// NodeFilter narrows the node list; nil asks nothing.
type NodeFilter struct {
	Status   *string
	RegionID *uuid.UUID
	Page     int64
	Limit    int
}

// Page gives a page of the live nodes, newest first, and how many there are.
func (n *Nodes) Page(ctx context.Context, f NodeFilter) ([]NodeRow, int, error) {
	return n.store.page(ctx, f)
}

// Live gives a node that is not deleted; false when there is none.
func (n *Nodes) Live(ctx context.Context, id uuid.UUID) (NodeRow, bool, error) {
	return n.store.live(ctx, id)
}

// RotationNode returns the minimal identity needed by certificate renewal.
func (n *Nodes) RotationNode(ctx context.Context, id uuid.UUID) (NodeRow, bool, error) {
	return n.store.live(ctx, id)
}

// SaveCertificate records a certificate only after the agent confirmed it on a
// fresh mTLS connection.
func (n *Nodes) SaveCertificate(ctx context.Context, id uuid.UUID, notAfter time.Time) error {
	_, err := n.store.db.Exec(ctx, `UPDATE nodes SET cert_not_after=$2, cert_from_handshake=false, updated_at=now() WHERE id=$1 AND deleted_at IS NULL`, id, notAfter)
	if err != nil {
		return fmt.Errorf("save node certificate: %w", err)
	}
	return nil
}

// ChainSecret gives a node's chain secret, nil while none was minted; false when
// there is no such node, deleted or not.
func (n *Nodes) ChainSecret(ctx context.Context, id uuid.UUID) ([]byte, bool, error) {
	return n.store.chainSecret(ctx, id)
}
