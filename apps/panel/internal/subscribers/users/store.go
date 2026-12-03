// Package users is the Subscribers context's module of users. In C1 it only reads:
// the records the subscription snapshot carries. Writing users stays with the old
// backend until C2.
package users

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/pgconv"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/contract"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/users/sqlcgen"
)

// Reader reads users for the contexts above.
type Reader struct {
	q *sqlcgen.Queries
}

// NewReader reads through db, a pool or a transaction.
func NewReader(db sqlcgen.DBTX) *Reader {
	return &Reader{q: sqlcgen.New(db)}
}

// TokenSHA256 is how the subscription knows a token without holding it.
func TokenSHA256(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// SnapshotUsers is every user that is not deleted, with its squads, ordered by id.
func (r *Reader) SnapshotUsers(ctx context.Context) ([]contract.UserRecord, error) {
	rows, err := r.q.LiveUsers(ctx)
	if err != nil {
		return nil, fmt.Errorf("users: %w", err)
	}
	members, err := r.q.Memberships(ctx)
	if err != nil {
		return nil, fmt.Errorf("memberships: %w", err)
	}
	squads := map[string][]string{}
	for _, m := range members {
		user := pgconv.UUID(m.UserID)
		squads[user] = append(squads[user], pgconv.UUID(m.GroupID))
	}
	out := make([]contract.UserRecord, 0, len(rows))
	for _, row := range rows {
		id := pgconv.UUID(row.ID)
		var protocols []string
		// The column is JSON written by the old backend; a value it would not
		// write reads as no protocols rather than stopping the whole snapshot.
		if err := json.Unmarshal(row.EnabledProtocols, &protocols); err != nil {
			protocols = nil
		}
		squadIDs := squads[id]
		if squadIDs == nil {
			// No membership means All (03-domain.md, «Подписчики»); the record says
			// so with an empty list, not with a missing one.
			squadIDs = []string{}
		}
		out = append(out, contract.UserRecord{
			ID:                    id,
			ShortID:               row.ShortID,
			Username:              row.Username,
			TokenSHA256:           TokenSHA256(row.SubscriptionToken),
			Status:                row.Status,
			ExpireAt:              pgconv.Time(row.ExpireAt),
			RevokedAt:             pgconv.Time(row.SubRevokedAt),
			TrafficLimitBytes:     pgconv.Int8(row.TrafficLimitBytes),
			TrafficLimitStrategy:  row.TrafficLimitStrategy,
			HwidDeviceLimit:       pgconv.Int4(row.HwidDeviceLimit),
			RoutingPreset:         pgconv.Text(row.RoutingPreset),
			CustomRoutingPresetID: pgconv.UUIDPtr(row.CustomRoutingPresetID),
			EnabledProtocols:      protocols,
			SquadIDs:              squadIDs,
			Credentials: contract.Credentials{
				XrayUUID:            pgconv.UUID(row.XrayUuid),
				HysteriaPassword:    row.HysteriaPassword,
				NaivePassword:       row.NaivePassword,
				AmneziawgPrivateKey: row.AmneziawgPrivateKey,
				AmneziawgPublicKey:  row.AmneziawgPublicKey,
			},
		})
	}
	return out, nil
}
