package bindings

import (
	"fmt"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/catalog/hostcreate"
)

func awgListenerBindingHTTPRefusal() error {
	db := &pgconn.PgError{
		Code: "23505", ConstraintName: "awg_port_listener_conflict", Detail: "443",
		Message: "secret detail", TableName: "secret detail",
	}
	if refusal := hostcreate.AWGPortListenerRefusal(fmt.Errorf("binding write: %w", db)); refusal != nil {
		return refusal
	}
	return db
}
