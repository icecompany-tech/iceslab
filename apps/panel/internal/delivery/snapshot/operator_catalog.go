package snapshot

import (
	"context"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/snapshot/sqlcgen"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/contract"
)

// OperatorCatalog builds only the catalog needed by the user's card. Its
// queries share the transaction that read the account and memberships. An
// operator endpoint list does not use client templates or response rules.
func OperatorCatalog(ctx context.Context, db sqlcgen.DBTX, id uuid.UUID, user contract.UserRecord, groups []contract.SquadRecord) (Snapshot, error) {
	s := Snapshot{Users: []contract.UserRecord{user}, Squads: groups}
	var err error
	s.DirectSettings, err = readDirectBaseSettings(ctx, db)
	if err != nil {
		return Snapshot{}, err
	}
	s.DirectSettings.Full = &FullSettings{JSONCatalog: true}
	target := pgtype.UUID{Bytes: id, Valid: true}
	s.DirectHosts, err = readDirectHosts(ctx, db, target)
	if err != nil {
		return Snapshot{}, err
	}
	s.AWGPeers, err = readAWGPeers(ctx, db, s.DirectHosts, target)
	if err != nil {
		return Snapshot{}, err
	}
	s.CascadeRecords, err = ReadCascadeRecords(ctx, db, s.DirectHosts)
	if err != nil {
		return Snapshot{}, err
	}
	return s, nil
}
