package nodematerial

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net"
	"net/netip"
	"strings"
	"time"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/nodematerial/sqlcgen"
	"github.com/jackc/pgx/v5"
)

// PanelClientIdentity is the persisted mTLS identity used by panel-to-node
// requests. The key is returned only to the caller and is never logged or
// written by this package.
type PanelClientIdentity = CertificatePair

// ReadPanelClient reads and validates the existing panel client identity
// without bootstrapping or mutating the authority row. Callers should keep the
// returned key in memory only for the duration of the request.
func ReadPanelClient(ctx context.Context, db sqlcgen.DBTX) (PanelClientIdentity, error) {
	row, err := sqlcgen.New(db).CompleteAuthority(ctx)
	if err != nil || row.PanelClientCertPem == nil || row.PanelClientKeyPem == nil {
		return PanelClientIdentity{}, errors.New("panel client identity unavailable")
	}
	root, err := loadIdentity(row.CertPem, row.PrivateKeyPem)
	if err != nil || !caUsable(root, time.Now()) {
		return PanelClientIdentity{}, errors.New("panel authority unusable")
	}
	client, err := loadIdentity(*row.PanelClientCertPem, *row.PanelClientKeyPem)
	if err != nil || !clientUsable(root, client, time.Now()) {
		return PanelClientIdentity{}, errors.New("panel client identity unusable")
	}
	return PanelClientIdentity{CertPEM: client.pem, KeyPEM: client.keyPEM}, nil
}

// CertificatePair is the short-lived handoff used by rotateCert. Callers must
// not persist it; the private key exists only for the request lifetime.
type CertificatePair struct {
	CertPEM string
	KeyPEM  string
}

func CertificateFromPayload(payload string) (CertificatePair, error) {
	b, err := base64.RawURLEncoding.DecodeString(payload)
	if err != nil {
		return CertificatePair{}, errors.New("decode node material")
	}
	var e envelope
	if err = json.Unmarshal(b, &e); err != nil || e.NodeCertPEM == "" || e.NodeKeyPEM == "" {
		return CertificatePair{}, errors.New("invalid node material")
	}
	return CertificatePair{CertPEM: e.NodeCertPEM, KeyPEM: e.NodeKeyPEM}, nil
}

// Issue signs a fresh node key and certificate under the stable panel CA. tx
// must use ReadCommitted so that a competing first-time bootstrap can be read.
// The node key is never persisted by this package.
func Issue(ctx context.Context, tx pgx.Tx, in Input) (Result, error) {
	if !in.valid() {
		return Result{}, errors.New("incomplete node installation inputs")
	}
	root, client, first, err := authority(ctx, sqlcgen.New(tx))
	if err != nil {
		return Result{}, err
	}
	blob, err := build(in, root, client, time.Now())
	if err != nil {
		return Result{}, err
	}
	return Result{Payload: blob, CABootstrapped: first}, nil
}

func authority(ctx context.Context, q *sqlcgen.Queries) (identity, identity, bool, error) {
	row, err := q.CompleteAuthority(ctx)
	first := false
	if errors.Is(err, pgx.ErrNoRows) {
		row, err = q.LockAuthority(ctx)
		if errors.Is(err, pgx.ErrNoRows) {
			first, err = insertAuthority(ctx, q)
			if err == nil {
				row, err = q.LockAuthority(ctx)
			}
		}
	}
	if err != nil {
		return identity{}, identity{}, false, errors.New("read panel authority")
	}
	now := time.Now()
	root, err := loadIdentity(row.CertPem, row.PrivateKeyPem)
	if err != nil || !caUsable(root, now) {
		return identity{}, identity{}, false, errors.New("unusable panel authority")
	}
	if row.PanelClientCertPem == nil && row.PanelClientKeyPem == nil {
		client, e := generateClient(root, now)
		if e != nil {
			return identity{}, identity{}, false, e
		}
		n, e := q.BackfillPanelClient(ctx, sqlcgen.BackfillPanelClientParams{PanelClientCertPem: &client.pem, PanelClientKeyPem: &client.keyPEM})
		if e != nil || n != 1 {
			return identity{}, identity{}, false, errors.New("backfill panel client identity")
		}
		return root, client, first, nil
	}
	if row.PanelClientCertPem == nil || row.PanelClientKeyPem == nil {
		return identity{}, identity{}, false, errors.New("incomplete panel client identity")
	}
	client, err := loadIdentity(*row.PanelClientCertPem, *row.PanelClientKeyPem)
	if err != nil || !clientUsable(root, client, now) {
		return identity{}, identity{}, false, errors.New("unusable panel client identity")
	}
	return root, client, first, nil
}

func insertAuthority(ctx context.Context, q *sqlcgen.Queries) (bool, error) {
	now := time.Now()
	root, err := generateAuthority(now)
	if err != nil {
		return false, err
	}
	client, err := generateClient(root, now)
	if err != nil {
		return false, err
	}
	n, err := q.InsertAuthority(ctx, sqlcgen.InsertAuthorityParams{CertPem: root.pem, PrivateKeyPem: root.keyPEM, PanelClientCertPem: &client.pem, PanelClientKeyPem: &client.keyPEM})
	if err != nil {
		return false, errors.New("store panel authority")
	}
	return n == 1, nil
}

// IssueRotationCertificate creates a fresh node leaf under the stable panel
// CA. The returned private key is ephemeral and must only be sent to the
// agent's rotateCert endpoint.
func IssueRotationCertificate(ctx context.Context, tx pgx.Tx, name, address string, sans []string) (CertificatePair, error) {
	if name == "" || address == "" {
		return CertificatePair{}, errors.New("incomplete node rotation inputs")
	}
	root, _, _, err := authority(ctx, sqlcgen.New(tx))
	if err != nil {
		return CertificatePair{}, err
	}
	now := time.Now()
	t, err := templateFor(name, now, 365*24*time.Hour)
	if err != nil {
		return CertificatePair{}, err
	}
	for _, name := range sans {
		name = strings.TrimSpace(name)
		if name == "" {
			continue
		}
		if ip, e := netip.ParseAddr(name); e == nil {
			t.IPAddresses = append(t.IPAddresses, net.IP(ip.AsSlice()))
		} else if !strings.ContainsAny(name, "\x00/:") {
			t.DNSNames = append(t.DNSNames, name)
		}
	}
	host := address
	if h, _, e := net.SplitHostPort(address); e == nil {
		host = h
	}
	if host != "" {
		if ip, e := netip.ParseAddr(host); e == nil {
			t.IPAddresses = append(t.IPAddresses, net.IP(ip.AsSlice()))
		} else if !strings.ContainsAny(host, "\x00/:") {
			t.DNSNames = append(t.DNSNames, host)
		}
	}
	if len(t.IPAddresses) == 0 && len(t.DNSNames) == 0 {
		return CertificatePair{}, errors.New("node rotation has no valid SAN")
	}
	t.ExtKeyUsage = nodeUsages()
	node, err := mint(t, root)
	if err != nil {
		return CertificatePair{}, err
	}
	return CertificatePair{CertPEM: node.pem, KeyPEM: node.keyPEM}, nil
}
