package membership

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	personalsource "github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/contract/productaccess/personal_source"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/exitrights"
	subscribers "github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/contract"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/contract/productaccess"
	wire "github.com/icecompany-tech/iceslab/packages/contract"
)

// SharedTicket binds the source via its stable ID. SharedSourceProof checks
// that ID against node, raw interface and local IP. This also lets recovery
// check the old ticket after the address has disappeared from inventory.
// The original revision protects the operator's selection. Later reservations
// for other users can advance the pool without invalidating this one.
func SharedTicket(a productaccess.Assignment, binding, node uuid.UUID, proof exitrights.SharedProof, revision int64) uuid.UUID {
	return uuid.NewSHA1(a.ID, []byte(strings.Join([]string{
		"iceslab/shared-source/v1", a.ProductID.String(), a.UserID.String(), proof.SquadID.String(),
		binding.String(), node.String(), proof.Source.AddressID,
		proof.Source.PublicIP, strconv.FormatInt(revision, 10),
	}, "\x00")))
}

// ResolveSharedTicket checks the pinned reservation and its original squad
// on each delivery, membership recheck and subscription snapshot.
func ResolveSharedTicket(ctx context.Context, tx personalsource.Tx, a productaccess.Assignment, binding, node uuid.UUID, snapshot wire.AddressSnapshot, now time.Time) (exitrights.PersonalSource, error) {
	proof, err := exitrights.SharedSourceProof(ctx, tx, a.ProductID, a.UserID, node, snapshot, now)
	if err != nil {
		return exitrights.PersonalSource{}, fmt.Errorf("check reserved source: %w", err)
	}
	if a.LeaseVersion <= 0 || proof.Revision < a.LeaseVersion || SharedTicket(a, binding, node, proof, a.LeaseVersion) != a.LeaseID {
		return exitrights.PersonalSource{}, subscribers.ErrPersonalSourceDenied
	}
	if err := subscribers.VerifySharedSourceSquad(ctx, tx, a.UserID, binding, node, proof.SquadID, now); err != nil {
		return exitrights.PersonalSource{}, fmt.Errorf("check source membership: %w", err)
	}
	return proof.Source, nil
}
