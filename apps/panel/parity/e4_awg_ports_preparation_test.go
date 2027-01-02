package parity_test

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/google/uuid"
	panelapp "github.com/icecompany-tech/iceslab/apps/panel/internal/app"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/awgports"
	"github.com/jackc/pgx/v5"
)

// awgPreparationState is deliberately limited to durable lifecycle data.  A
// preparation read must not update the reservation or its generated range,
// and the proof is compared as opaque JSON so no credential-like value is ever
// included in a failure message.
type awgPreparationState struct {
	Exists    bool
	Phase     string
	Revision  int64
	LeaseID   string
	ExitNode  string
	PublicIP  string
	LocalIP   string
	Transport string
	First     int32
	Last      int32
	PeerFirst int32
	Proof     string
	Span      string
	UpdatedAt string
	Rows      int64
}

func readAWGPreparationState(t *testing.T, f productAccessOperator, deviceID, reservationID uuid.UUID) awgPreparationState {
	t.Helper()
	var s awgPreparationState
	err := f.pool.QueryRow(f.ctx, `
		SELECT phase,revision,lease_id::text,exit_node_id::text,public_ip::text,local_ip::text,
		       transport,first_port,last_port,peer_first,proof::text,public_port_span::text,updated_at::text
		FROM panel.awg_port_reservations
		WHERE device_id=$1 AND id=$2`, deviceID, reservationID).Scan(
		&s.Phase, &s.Revision, &s.LeaseID, &s.ExitNode, &s.PublicIP, &s.LocalIP,
		&s.Transport, &s.First, &s.Last, &s.PeerFirst, &s.Proof, &s.Span, &s.UpdatedAt)
	if err == nil {
		s.Exists = true
	} else if err != pgx.ErrNoRows {
		t.Fatal("read AWG preparation reservation state")
	}
	if err := f.pool.QueryRow(f.ctx,
		"SELECT count(*) FROM panel.awg_port_reservations WHERE device_id=$1", deviceID).Scan(&s.Rows); err != nil {
		t.Fatal("count AWG preparation reservations")
	}
	return s
}

func resolveAWGPreparation(t *testing.T, f productAccessOperator, deviceID, reservationID uuid.UUID, expectedVersion int64) (awgports.Request, awgports.Proof, error) {
	t.Helper()
	tx, err := f.pool.BeginTx(f.ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return awgports.Request{}, awgports.Proof{}, err
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	request, proof, err := panelapp.ResolveAWGPortPreparation(f.ctx, tx, deviceID, reservationID, expectedVersion)
	if err == nil {
		// Commit on success so the subsequent independent read detects any
		// accidental changes instead of hiding them behind a rollback.
		if err := tx.Commit(f.ctx); err != nil {
			t.Fatal("commit AWG port preparation observation")
		}
	}
	return request, proof, err
}

func expectAWGPreparationRefusal(t *testing.T, f productAccessOperator, deviceID, reservationID uuid.UUID, expectedVersion int64) {
	t.Helper()
	request, proof, err := resolveAWGPreparation(t, f, deviceID, reservationID, expectedVersion)
	if err == nil || request != (awgports.Request{}) || proof != (awgports.Proof{}) {
		t.Fatal("AWG port preparation refusal returned data")
	}
}

func assertAWGPreparationProof(t *testing.T, request awgports.Request, proof awgports.Proof, deviceID, reservationID uuid.UUID) {
	t.Helper()
	if request.ID != reservationID || request.DeviceID != deviceID || request.Transport != "tcp" ||
		request.First != 24011 || request.Last != 24013 || request.PeerFirst != 24011 || !request.Valid() {
		t.Fatal("AWG port preparation returned a non-matching first TCP request")
	}
	if proof.LinkID == uuid.Nil || proof.PairID == uuid.Nil || proof.OwnerID == uuid.Nil ||
		proof.ProfileID == uuid.Nil || proof.BindingID == uuid.Nil || proof.EntryNodeID == uuid.Nil ||
		proof.ExitNodeID == uuid.Nil || proof.ProductID == uuid.Nil || proof.LeaseID == uuid.Nil ||
		proof.AddressID == uuid.Nil || proof.LeaseVersion <= 0 || proof.PairVersion <= 0 ||
		!proof.LocalIP.Is4() || !proof.PublicIP.Is4() || !proof.PeerIP.Is4() || proof.RouteDeadline.IsZero() ||
		!proof.RouteDeadline.After(time.Now().UTC()) {
		t.Fatal("AWG port preparation returned an incomplete route proof")
	}
}

func checkAWGPortPreparation(t *testing.T, f productAccessOperator, deviceID, reservationID uuid.UUID, released bool) {
	t.Helper()
	state := readAWGPreparationState(t, f, deviceID, reservationID)
	if !state.Exists || state.Revision <= 0 {
		t.Fatal("missing AWG port preparation reservation")
	}
	if state.Transport != "tcp" || state.First != 24011 || state.Last != 24013 || state.PeerFirst != 24011 || state.Span != "[24011,24014)" {
		t.Fatal("AWG port preparation reservation is not the first TCP range")
	}
	if released {
		if state.Phase != "released" {
			t.Fatal("AWG port preparation release state is not terminal")
		}
	} else if state.Phase != "reserved" {
		t.Fatal("AWG port preparation requires the initial reserved state")
	}

	before := state
	request, proof, err := resolveAWGPreparation(t, f, deviceID, reservationID, state.Revision)
	after := readAWGPreparationState(t, f, deviceID, reservationID)
	if before != after {
		t.Fatal("AWG port preparation changed durable state")
	}
	if released {
		if err == nil || request != (awgports.Request{}) || proof != (awgports.Proof{}) {
			t.Fatal("released AWG port preparation was accepted")
		}
	} else {
		if err != nil {
			t.Fatal("reserved AWG port preparation was rejected")
		}
		assertAWGPreparationProof(t, request, proof, deviceID, reservationID)
	}

	// Every negative identity/revision path must return zero values and leave
	// the original reservation and its slots byte-for-byte unchanged.
	negative := func(label string, id, device uuid.UUID, version int64) {
		t.Helper()
		before := readAWGPreparationState(t, f, deviceID, reservationID)
		expectAWGPreparationRefusal(t, f, device, id, version)
		after := readAWGPreparationState(t, f, deviceID, reservationID)
		if before != after {
			t.Fatalf("AWG preparation %s changed durable state", label)
		}
	}
	negative("wrong device", reservationID, uuid.New(), state.Revision)
	negative("unknown reservation", uuid.New(), deviceID, state.Revision)
	if released {
		negative("released replay", reservationID, deviceID, 1)
	} else {
		negative("wrong positive revision", reservationID, deviceID, 2)
	}
	stale := state.Revision - 1
	if stale < 0 {
		stale = 0
	}
	negative("stale revision", reservationID, deviceID, stale)

	// Decode the persisted envelope only to ensure the resolver returned the
	// complete trusted request/proof pair, without logging any field contents.
	if state.Proof == "" {
		t.Fatal("AWG preparation reservation has no proof envelope")
	}
	var envelope struct {
		Request awgports.Request
		Proof   awgports.Proof
	}
	if err := json.Unmarshal([]byte(state.Proof), &envelope); err != nil {
		t.Fatal("AWG preparation proof envelope is not valid JSON")
	}
	if !released && (envelope.Request != request || envelope.Proof != proof) {
		t.Fatal("AWG preparation proof envelope does not match the resolver")
	}
}
