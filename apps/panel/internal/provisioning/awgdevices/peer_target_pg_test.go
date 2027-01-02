package awgdevices_test

import (
	"context"
	"errors"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/awgdevices"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/awgdevices/sqlcgen"
)

func checkAmbiguousTarget(t *testing.T, ctx context.Context, pool *pgxpool.Pool, ref awgdevices.PeerRef) {
	t.Helper()
	for _, phase := range []string{"active", "applying", "withdrawing", "withdrawn"} {
		t.Run("target_"+phase, func(t *testing.T) {
			tx, err := pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead})
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tx.Rollback(ctx) }()
			if err := sqlcgen.New(tx).MarkAWGWriter(ctx); err != nil {
				t.Fatal(err)
			}
			// Model another binding inside the rolled-back fixture only. An
			// applying device can be absent from the previously confirmed set.
			if _, err := tx.Exec(ctx, `INSERT INTO panel.awg_deliveries
                (binding_id,node_id,owner_id,profile_id,revision,phase,confirmed_devices,applying_device)
                VALUES ($1,$2,$3,$4,1,$5,
                    CASE WHEN $5='applying' THEN '{}'::uuid[] ELSE ARRAY[$6::uuid] END,
                    CASE WHEN $5='applying' THEN $6::uuid END)`,
				uuid.New(), uuid.New(), ref.OwnerID, ref.ProfileID, phase, ref.DeviceID); err != nil {
				t.Fatal(err)
			}
			got, err := awgdevices.ResolvePeerTarget(ctx, tx, ref.Identity)
			ip, continuity := awgdevices.CheckPeerContinuity(ctx, tx, ref)
			if phase == "withdrawn" {
				if err != nil || got != ref || continuity != nil || !ip.IsValid() {
					t.Fatal("withdrawn history blocked a valid receipt")
				}
				return
			}
			if got != (awgdevices.PeerRef{}) || !errors.Is(err, awgdevices.ErrDeliveryChanged) || ip.IsValid() || !errors.Is(continuity, awgdevices.ErrDeliveryChanged) {
				t.Fatal("ambiguous target allowed route selection")
			}
		})
	}
}
