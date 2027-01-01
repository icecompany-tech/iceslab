package app

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"time"

	"github.com/google/uuid"
	fleet "github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/contract"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/awgdevices"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/awgports"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/nativegre"
	subscribers "github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/contract"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// AWGPortLookupHandler belongs on a private, client-certificate-only listener.
// Never mount this on the operator or subscription router.
type AWGPortLookupHandler struct{ Pool *pgxpool.Pool }

type portLookupRequest struct {
	Node        uuid.UUID `json:"node"`
	Generation  uuid.UUID `json:"generation"`
	Reservation uuid.UUID `json:"reservation"`
	Version     int64     `json:"version"`
	Nonce       uuid.UUID `json:"nonce"`
}
type portLookupResponse struct {
	Command    fleet.PortInstallCommand `json:"command"`
	RouteUntil time.Time                `json:"routeUntil"`
	LeaseUntil time.Time                `json:"leaseUntil"`
}

func (h AWGPortLookupHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	c := r.TLS
	if c == nil || !c.HandshakeComplete || c.Version != tls.VersionTLS13 || len(c.PeerCertificates) == 0 || len(c.VerifiedChains) == 0 || len(c.VerifiedChains[0]) == 0 {
		w.WriteHeader(403)
		return
	}
	leaf := c.PeerCertificates[0]
	now := time.Now()
	if leaf == nil || len(leaf.Raw) == 0 || leaf.IsCA || now.Before(leaf.NotBefore) || !now.Before(leaf.NotAfter) || !leaf.Equal(c.VerifiedChains[0][0]) {
		w.WriteHeader(403)
		return
	}
	if r.Method != "POST" || r.RequestURI != "/v1/awg/ports/lookup" || r.URL.RawQuery != "" || r.URL.ForceQuery || len(r.Header.Values("Content-Type")) != 1 || r.Header.Get("Content-Type") != "application/json" ||
		len(r.Header.Values("Origin"))+len(r.Header.Values("Authorization"))+len(r.Header.Values("Cookie"))+len(r.Header.Values("Content-Encoding")) != 0 {
		w.WriteHeader(400)
		return
	}
	raw, e := io.ReadAll(http.MaxBytesReader(w, r.Body, 512))
	var q portLookupRequest
	if e != nil || json.Unmarshal(raw, &q) != nil || q.Version != 2 || q.Node == uuid.Nil || q.Generation == uuid.Nil || q.Reservation == uuid.Nil || q.Nonce == uuid.Nil {
		w.WriteHeader(400)
		return
	}
	want, e := json.Marshal(q)
	if e != nil || !bytes.Equal(raw, want) {
		w.WriteHeader(400)
		return
	}
	if h.Pool == nil {
		w.WriteHeader(409)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 750*time.Millisecond)
	defer cancel()
	var answer portLookupResponse
	e = pgx.BeginTxFunc(ctx, h.Pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead}, func(tx pgx.Tx) error {
		var err error
		answer, err = lookupPort(ctx, tx, q, sha256.Sum256(leaf.Raw))
		return err
	})
	if e != nil || ctx.Err() != nil || !time.Now().Before(answer.RouteUntil) {
		w.WriteHeader(409)
		return
	}
	data, e := json.Marshal(answer)
	if e != nil {
		w.WriteHeader(409)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(data)
}

// ARM already holds the mutation locks across its RPC. Read the last
// committed dispatch, never reacquire the reservation or product writer
// lock on this reverse path. A lookup alone cannot open a listener.
func lookupPort(ctx context.Context, tx pgx.Tx, q portLookupRequest, leaf [32]byte) (portLookupResponse, error) {
	var empty portLookupResponse
	p, until, e := awgports.LookupDispatch(ctx, tx, q.Reservation, q.Node, q.Generation, leaf)
	if e != nil {
		return empty, fmt.Errorf("lookup AWG port dispatch: %w", e)
	}
	r := p.Request
	ref, e := awgdevices.ResolveDeviceTarget(ctx, tx, r.DeviceID)
	if e != nil || ref.DeviceRevision != r.DeviceRevision || ref.DeliveryRevision != r.DeliveryRevision {
		return empty, awgports.ErrChanged
	}
	link, e := peerLink(ref.Identity)
	if e != nil || link != p.Proof.LinkID {
		return empty, awgports.ErrChanged
	}
	deadline, e := subscribers.CheckAWGDeviceAccessDeadline(ctx, tx, ref.OwnerID, ref.ProfileID, ref.BindingID, ref.NodeID)
	if e != nil {
		return empty, fmt.Errorf("check AWG device access deadline: %w", e)
	}
	current := awgports.Application{Publication: p}
	if e = current.CheckAuthority(ctx, tx, func(ctx context.Context, tx pgx.Tx, now time.Time) (awgports.Proof, error) {
		return authorizeAWGPorts(ctx, tx, link, ref, r, now)
	}); e != nil {
		return empty, fmt.Errorf("check AWG port authority: %w", e)
	}
	plan, _, e := nativegre.ReadActiveAWGRoute(ctx, tx, link, time.Now().UTC())
	if e != nil || plan.Exit.Generation != q.Generation || plan.ValidUntil.After(until) || deadline != nil && plan.ValidUntil.After(*deadline) {
		return empty, awgports.ErrChanged
	}
	digest, e := plan.Digest()
	if e != nil || digest != p.RouteDigest || p.CheckArmSession(ctx, tx) != nil {
		return empty, awgports.ErrChanged
	}
	cmd := portCommand(p)
	cmd.Nonce = q.Nonce
	return portLookupResponse{cmd, plan.ValidUntil.UTC(), until}, nil
}
