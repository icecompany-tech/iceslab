package nativegre

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"strconv"
	"time"

	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/node/internal/awgports"
)

// ErrPortLookupDenied is returned only for an explicit, authenticated
// refusal. It never permits a retry with the proposed installation.
var ErrPortLookupDenied = errors.New("AWG port reservation unavailable")

type portLookupRequest struct {
	Node        uuid.UUID `json:"node"`
	Generation  uuid.UUID `json:"generation"`
	Reservation uuid.UUID `json:"reservation"`
	Version     int64     `json:"version"`
	Nonce       uuid.UUID `json:"nonce"`
}
type portLookupResponse struct {
	Command    awgports.InstallCommand `json:"command"`
	RouteUntil time.Time               `json:"routeUntil"`
	LeaseUntil time.Time               `json:"leaseUntil"`
}

// NewAWGPortLookup uses a fixed, independently provisioned panel endpoint.
// No install request can choose the destination, trust roots or panel pin.
func NewAWGPortLookup(node, generation uuid.UUID, serverName string, pin [32]byte, roots *x509.CertPool, cert tls.Certificate, dial func(context.Context) (net.Conn, error)) (AWGPortLookup, error) {
	if node == uuid.Nil || generation == uuid.Nil || serverName == "" || pin == ([32]byte{}) || roots == nil || len(cert.Certificate) == 0 || cert.PrivateKey == nil || dial == nil {
		return nil, ErrNativeGREUnready
	}
	tr := &http.Transport{
		DialContext:       func(ctx context.Context, _, _ string) (net.Conn, error) { return dial(ctx) },
		DisableKeepAlives: true, DisableCompression: true, MaxResponseHeaderBytes: 4096,
		TLSClientConfig: &tls.Config{MinVersion: tls.VersionTLS13, ServerName: serverName, RootCAs: roots.Clone(), Certificates: []tls.Certificate{cert},
			VerifyConnection: func(cs tls.ConnectionState) error {
				if len(cs.VerifiedChains) == 0 || len(cs.PeerCertificates) == 0 || cs.PeerCertificates[0].IsCA || sha256.Sum256(cs.PeerCertificates[0].Raw) != pin {
					return ErrNativeGREUnready
				}
				return nil
			}},
	}
	return func(ctx context.Context, key awgports.ReservationRef) (AWGPortGrant, error) {
		var empty AWGPortGrant
		if key.ID == uuid.Nil || key.Version != 2 || ctx.Err() != nil {
			return empty, ErrNativeGREUnready
		}
		nonce, e := uuid.NewRandom()
		if e != nil {
			return empty, ErrNativeGREUnready
		}
		q := portLookupRequest{node, generation, key.ID, key.Version, nonce}
		raw, e := json.Marshal(q)
		if e != nil {
			return empty, ErrNativeGREUnready
		}
		ctx, cancel := context.WithTimeout(ctx, 900*time.Millisecond)
		defer cancel()
		req, e := http.NewRequestWithContext(ctx, "POST", "https://panel.invalid/v1/awg/ports/lookup", bytes.NewReader(raw))
		if e != nil {
			return empty, ErrNativeGREUnready
		}
		req.Header.Set("Content-Type", "application/json")
		res, e := tr.RoundTrip(req)
		if e != nil {
			return empty, ErrNativeGREUnready
		}
		defer res.Body.Close()
		if res.StatusCode == http.StatusConflict && res.Header.Get("Cache-Control") == "no-store" && len(res.Header.Values("Content-Encoding")) == 0 {
			if b, err := io.ReadAll(io.LimitReader(res.Body, 1)); err == nil && len(b) == 0 && ctx.Err() == nil {
				return empty, ErrPortLookupDenied
			}
		}
		if res.StatusCode != 200 || len(res.Header.Values("Content-Type")) != 1 || res.Header.Get("Content-Type") != "application/json" || len(res.Header.Values("Content-Encoding")) != 0 {
			return empty, ErrNativeGREUnready
		}
		body, e := io.ReadAll(io.LimitReader(res.Body, 2049))
		if e != nil || ctx.Err() != nil {
			return empty, ErrNativeGREUnready
		}
		return decodePortLookup(body, q, time.Now())
	}, nil
}

func decodePortLookup(body []byte, req portLookupRequest, now time.Time) (AWGPortGrant, error) {
	var x portLookupResponse
	if len(body) > 2048 || json.Unmarshal(body, &x) != nil {
		return AWGPortGrant{}, ErrNativeGREConflict
	}
	raw, e := json.Marshal(x)
	q := x.Command
	if e != nil || !bytes.Equal(body, raw) || !q.Valid(false) || q.Node != req.Node || q.Generation != req.Generation || q.Reservation != req.Reservation || q.Version != req.Version ||
		q.Nonce != req.Nonce || x.RouteUntil.Unix() != q.Until || !x.RouteUntil.After(now) || x.RouteUntil.After(x.LeaseUntil) {
		return AWGPortGrant{}, ErrNativeGREConflict
	}
	return AWGPortGrant{
		Installation: q.Installation,
		Reservation: awgports.Reservation{Ref: awgports.ReservationRef{ID: q.Reservation, Version: q.Version}, DeviceID: q.Device, LeaseID: q.Lease, LeaseVersion: q.LeaseVersion, LeaseUntil: x.LeaseUntil.UTC(),
			LocalIP: q.Local, PeerIP: q.Peer, Transport: q.Transport, First: q.First, Last: q.Last, PeerFirst: q.PeerFirst},
		Fence: NativeGREFence{Side: NativeGREExit, LinkID: q.Link, AttemptID: q.Attempt, NodeID: q.Node, Generation: q.Generation, Revision: strconv.FormatUint(q.Revision, 10), PlanSHA256: q.Plan, ValidUntil: x.RouteUntil.UTC()},
	}, nil
}
