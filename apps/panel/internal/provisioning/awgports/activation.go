package awgports

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"net/netip"

	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/awgports/sqlcgen"
	"github.com/jackc/pgx/v5"
)

type Application struct {
	Publication
	Intent, Leaf [32]byte
}

// ReadApplication never reconstructs missing evidence. Revoke and release
// deliberately make the installation undiscoverable here.
func ReadApplication(ctx context.Context, tx pgx.Tx, device, id uuid.UUID) (Application, error) {
	if tx == nil || device == uuid.Nil || id == uuid.Nil {
		return Application{}, ErrChanged
	}
	row, err := sqlcgen.New(tx).ReadAWGPortApplication(ctx, sqlcgen.ReadAWGPortApplicationParams{ID: id, Device: device})
	if errors.Is(err, pgx.ErrNoRows) {
		return Application{}, ErrChanged
	}
	if err != nil {
		return Application{}, err
	}
	return decodeApplication(row.Proof, id, device, row.Installation, row.Generation, row.RouteDigest, row.Intent, row.LeafSha256)
}

func decodeApplication(data []byte, id, device, installation, generation uuid.UUID, routeDigest string, intent, leaf []byte) (Application, error) {
	var saved struct {
		Request Request
		Proof   Proof
	}
	if len(intent) != 32 || len(leaf) != 32 || json.Unmarshal(data, &saved) != nil || saved.Request.ID != id || saved.Request.DeviceID != device {
		return Application{}, ErrChanged
	}
	a := Application{Publication: Publication{Request: saved.Request, Proof: saved.Proof, Installation: installation, Generation: generation, RouteDigest: routeDigest}, Intent: [32]byte(intent), Leaf: [32]byte(leaf)}
	if _, err := a.saved(); err != nil || a.Intent == [32]byte{} || a.Leaf == [32]byte{} || !hasPreparationTime(a.Proof) {
		return Application{}, ErrChanged
	}
	return a, nil
}

// CheckAuthority requires the caller's device access locks. Run in separate
// transactions before any observation and again before publishing it.
func (a Application) CheckAuthority(ctx context.Context, tx pgx.Tx, authorize Authority) error {
	if tx == nil || authorize == nil {
		return ErrChanged
	}
	proof, err := checkPortAuthority(ctx, tx, sqlcgen.New(tx), a.Request, a.Proof.LinkID, a.Proof.PairID, authorize)
	if err != nil {
		return err
	}
	if proof != a.Proof || !hasPreparationTime(proof) {
		return ErrChanged
	}
	return nil
}

// Each endpoint receives a distinct challenge. The trusted probe returns
// what arrived at the opposite endpoint and the socket tuples it observed.
type PortChallenge struct {
	Installation, Device, Reservation, Nonce uuid.UUID
	Transport                                string
	Ports                                    []PortPair
}
type PortPair struct {
	Public, Peer       netip.AddrPort
	ToPeer, ToObserver uuid.UUID
}
type PortObservation struct {
	Transport                         string
	Observer, Source, Receiver, Reply netip.AddrPort
	AtPeer, AtObserver                uuid.UUID
}

// Observer is an internal trusted dependency, never an operator-provided
// callback, destination or HTTP request body.
type Observer func(context.Context, PortChallenge) ([]PortObservation, error)

type Observation struct {
	application Application
	nonce       uuid.UUID
	digest      [32]byte
}

func (a Application) Observe(ctx context.Context, probe Observer) (Observation, error) {
	r, p := a.Request, a.Proof
	if probe == nil || !r.Valid() || !p.PeerIP.Is4() || !p.PublicIP.Is4() || !hasPreparationTime(p) || ctx.Err() != nil {
		return Observation{}, ErrChanged
	}
	nonce, e := uuid.NewRandom()
	if e != nil {
		return Observation{}, e
	}
	c := PortChallenge{Installation: a.Installation, Device: r.DeviceID, Reservation: r.ID, Nonce: nonce, Transport: r.Transport}
	for port := r.First; port <= r.Last; port++ {
		in, e := uuid.NewRandom()
		if e != nil {
			return Observation{}, e
		}
		out, e := uuid.NewRandom()
		if e != nil {
			return Observation{}, e
		}
		c.Ports = append(c.Ports, PortPair{netip.AddrPortFrom(p.PublicIP, uint16(port)), netip.AddrPortFrom(p.PeerIP, uint16(r.PeerFirst+port-r.First)), in, out})
	}
	request := c
	request.Ports = append([]PortPair(nil), c.Ports...)
	results, e := probe(ctx, request)
	if e != nil {
		return Observation{}, e
	}
	if len(results) != len(c.Ports) || ctx.Err() != nil || !hasPreparationTime(p) {
		return Observation{}, ErrChanged
	}
	for i, got := range results {
		want := c.Ports[i]
		if got.Transport != r.Transport || got.Reply != want.Public || got.Receiver != want.Peer ||
			got.Source != got.Observer || !got.Observer.Addr().Is4() || !got.Observer.Addr().IsGlobalUnicast() || got.Observer.Port() == 0 ||
			got.Observer.Addr() == p.LocalIP || got.Observer.Addr() == p.PublicIP || got.Observer.Addr() == p.PeerIP ||
			got.AtPeer != want.ToPeer || got.AtObserver != want.ToObserver {
			return Observation{}, ErrChanged
		}
	}
	b, err := json.Marshal(struct {
		Application Application
		Challenge   PortChallenge
		Results     []PortObservation
	}{a, c, results})
	if err != nil {
		return Observation{}, err
	}
	return Observation{a, nonce, sha256.Sum256(b)}, nil
}

// Confirm holds the authority locks through the final compare-and-set. The
// caller must also verify the exact pinned exit in this transaction.
func (a Application) Confirm(ctx context.Context, tx pgx.Tx, o Observation, authorize Authority) error {
	if o.application != a || o.digest == [32]byte{} || o.nonce == uuid.Nil || ctx.Err() != nil {
		return ErrChanged
	}
	if err := a.CheckAuthority(ctx, tx, authorize); err != nil {
		return err
	}
	saved, err := a.saved()
	if err != nil {
		return err
	}
	v, err := sqlcgen.New(tx).ConfirmAWGPortActivation(ctx, sqlcgen.ConfirmAWGPortActivationParams{Nonce: o.nonce, Transcript: o.digest[:], ID: a.Request.ID, Device: a.Request.DeviceID, Node: a.Proof.ExitNodeID, Saved: saved, Installation: a.Installation, Generation: a.Generation, RouteDigest: a.RouteDigest, IntentHash: a.Intent[:], LeafHash: a.Leaf[:]})
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrChanged
	}
	if err != nil {
		return err
	}
	if v != 3 || !hasPreparationTime(a.Proof) || ctx.Err() != nil {
		return ErrChanged
	}
	return nil
}
