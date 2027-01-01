package awgports

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/awgports/sqlcgen"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// CheckLookupSchema exercises the same query as the listener without
// selecting a valid reservation or relying on any enrolled exit.
func CheckLookupSchema(ctx context.Context, pool *pgxpool.Pool) error {
	if pool == nil {
		return ErrChanged
	}
	_, e := sqlcgen.New(pool).ReadAWGPortLookup(ctx, sqlcgen.ReadAWGPortLookupParams{})
	if !errors.Is(e, pgx.ErrNoRows) {
		return ErrChanged
	}
	return nil
}

// LookupDispatch authenticates the exit against its current certificate pin.
// The caller must recheck policy and route in this same repeatable-read snapshot.
func LookupDispatch(ctx context.Context, tx pgx.Tx, id, node, generation uuid.UUID, leaf [32]byte) (Publication, time.Time, error) {
	if tx == nil || leaf == ([32]byte{}) || id == uuid.Nil || node == uuid.Nil || generation == uuid.Nil {
		return Publication{}, time.Time{}, ErrChanged
	}
	row, err := sqlcgen.New(tx).ReadAWGPortLookup(ctx, sqlcgen.ReadAWGPortLookupParams{ID: id, Node: node, Generation: generation, Leaf: leaf[:]})
	var saved struct {
		Request Request
		Proof   Proof
	}
	if err != nil || json.Unmarshal(row.Proof, &saved) != nil {
		return Publication{}, time.Time{}, ErrChanged
	}
	r, b := saved.Request, saved.Proof
	p := Publication{Request: r, Proof: b, Generation: generation, Installation: row.Installation, RouteDigest: row.RouteDigest}
	if _, err = p.saved(); err != nil || !hasPreparationTime(b) || r.ID != id || r.DeviceID != row.DeviceID || b.ExitNodeID != node || b.LeaseID != row.LeaseID ||
		r.Transport != row.Transport || r.First != row.FirstPort || r.Last != row.LastPort || r.PeerFirst != row.PeerFirst ||
		b.LocalIP.String() != row.LocalAddr || b.PublicIP.String() != row.PublicAddr || b.RouteDeadline.After(row.ExpiresAt) {
		return Publication{}, time.Time{}, ErrChanged
	}
	return p, row.ExpiresAt.UTC(), nil
}
