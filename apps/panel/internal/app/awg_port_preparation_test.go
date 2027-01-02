package app

import (
	"errors"
	"testing"

	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/awgports"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/contract/productaccess"
	"github.com/jackc/pgx/v5"
)

func TestResolveAWGPortPreparationInvalidReference(t *testing.T) {
	id := uuid.New()
	for _, tc := range []struct {
		name                string
		tx                  pgx.Tx
		device, reservation uuid.UUID
		version             int64
	}{
		{"nil transaction", nil, id, id, 1},
		{"missing device", unusedAWGPortTx{}, uuid.Nil, id, 1},
		{"missing reservation", unusedAWGPortTx{}, id, uuid.Nil, 1},
		{"zero version", unusedAWGPortTx{}, id, id, 0},
		{"negative version", unusedAWGPortTx{}, id, id, -1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, p, err := ResolveAWGPortPreparation(t.Context(), tc.tx, tc.device, tc.reservation, tc.version)
			if !errors.Is(err, productaccess.ErrInvalid) || r != (awgports.Request{}) || p != (awgports.Proof{}) {
				t.Fatal("invalid preparation returned authority")
			}
		})
	}
}

// Any database access with an invalid reference fails this test.
type unusedAWGPortTx struct{ pgx.Tx }
