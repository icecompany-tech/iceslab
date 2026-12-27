package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/danielgtaylor/huma/v2"
	journal "github.com/icecompany-tech/iceslab/apps/panel/internal/journal/contract"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/httpjson"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/awgports"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/contract/productaccess"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

func registerAWGPorts(api, admin huma.API, p Parts, pool *pgxpool.Pool, clock kernel.Clock) {
	const path = "/api/product-access/awg-devices/{id}/ports/{reservationId}"
	type reply struct{ Body awgports.Status }
	huma.Register(admin, huma.Operation{OperationID: "getAWGPortReservation", Method: http.MethodGet, Path: path, Tags: []string{"product-access"}}, func(ctx context.Context, in *awgPortPath) (*reply, error) {
		device, id, ok := in.ids()
		if !ok {
			return nil, productAccessError(productaccess.ErrInvalid)
		}
		ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		var out reply
		err := pgx.BeginTxFunc(ctx, pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
			state, err := awgports.Read(ctx, tx, device, id)
			if errors.Is(err, pgx.ErrNoRows) {
				return productaccess.ErrNotFound
			}
			if err != nil {
				return fmt.Errorf("load AWG port: %w", err)
			}
			out.Body = state
			return nil
		})
		if err != nil {
			return nil, productAccessError(err)
		}
		return &out, nil
	})
	huma.Register(admin, huma.Operation{OperationID: "putAWGPortReservation", Method: http.MethodPut, Path: path, Tags: []string{"product-access"}, MaxBodyBytes: httpjson.BodyLimit}, func(ctx context.Context, in *awgPortInput) (*reply, error) {
		r, version, ok := parseAWGPort(in)
		if !ok {
			return nil, productAccessError(productaccess.ErrInvalid)
		}
		ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		state, err := writeAWGPorts(ctx, pool, p, clock, r, version)
		if err != nil {
			return nil, productAccessError(err)
		}
		return &reply{Body: state}, nil
	})
	op := api.OpenAPI().Paths[path]
	op.Put = documentNodeWrite(op.Put, awgPortSchema())
}

func writeAWGPorts(ctx context.Context, pool *pgxpool.Pool, p Parts, clock kernel.Clock, r awgports.Request, expected int64) (awgports.Status, error) {
	actor, err := operatorAuditActor(ctx)
	if err != nil {
		return awgports.Status{}, err
	}
	var state awgports.Status
	err = pgx.BeginTxFunc(ctx, pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
		var e error
		created := true
		label := "AWG ports reserved"
		if expected == 0 {
			state, created, e = reserveDevicePorts(ctx, tx, r)
		} else {
			// Losing a grant must not prevent withdrawal of its reservations.
			state, e = awgports.Withdraw(ctx, tx, r.DeviceID, r.ID, expected)
			label = "AWG port withdrawal requested"
		}
		if e != nil {
			return fmt.Errorf("change AWG port: %w", e)
		}
		if !created {
			return nil
		}
		return journal.NewWriter(tx, nil, clock, p.Logger).Record(ctx, journal.Entry{Action: "settings.update", Actor: actor, Outcome: "ok",
			Detail: json.RawMessage(`{"changed":["productAccess.awgPorts"]}`), Target: journal.Party{Kind: "settings", ID: &r.ID, Label: label}})
	})
	if err != nil {
		var db *pgconn.PgError
		if errors.Is(err, pgx.ErrNoRows) || errors.Is(err, awgports.ErrChanged) || errors.As(err, &db) && (db.Code == "23505" || db.Code == "23P01" || db.Code == "40001" || db.Code == "40P01" || db.Code == "55P03" || db.Code == "55000") {
			return awgports.Status{}, productaccess.ErrConflict
		}
		return awgports.Status{}, fmt.Errorf("write AWG port reservation: %w", err)
	}
	return state, nil
}
