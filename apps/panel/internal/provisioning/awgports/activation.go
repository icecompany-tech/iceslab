package awgports

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/netip"

	"github.com/google/uuid"
)

type Application struct {
	Publication
	Intent, Leaf [32]byte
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
		return Observation{}, fmt.Errorf("create AWG observation nonce: %w", e)
	}
	c := PortChallenge{Installation: a.Installation, Device: r.DeviceID, Reservation: r.ID, Nonce: nonce, Transport: r.Transport}
	for port := r.First; port <= r.Last; port++ {
		in, e := uuid.NewRandom()
		if e != nil {
			return Observation{}, fmt.Errorf("create AWG peer challenge: %w", e)
		}
		out, e := uuid.NewRandom()
		if e != nil {
			return Observation{}, fmt.Errorf("create AWG observer challenge: %w", e)
		}
		c.Ports = append(c.Ports, PortPair{netip.AddrPortFrom(p.PublicIP, uint16(port)), netip.AddrPortFrom(p.PeerIP, uint16(r.PeerFirst+port-r.First)), in, out})
	}
	request := c
	request.Ports = append([]PortPair(nil), c.Ports...)
	results, e := probe(ctx, request)
	if e != nil {
		return Observation{}, fmt.Errorf("observe AWG port: %w", e)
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
		return Observation{}, fmt.Errorf("encode AWG port observation: %w", err)
	}
	return Observation{a, nonce, sha256.Sum256(b)}, nil
}
