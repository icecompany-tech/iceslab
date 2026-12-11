package nodematerial

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"strings"
	"time"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/nodematerial/sqlcgen"
	"github.com/jackc/pgx/v5"
)

// IssueRotationCertificate creates a fresh node leaf under the stable panel
// CA. The returned private key is ephemeral and must only be sent to the
// agent's rotateCert endpoint.
func IssueRotationCertificate(ctx context.Context, tx pgx.Tx, in Input, sans []string) (CertificatePair, error) {
	if !in.valid() {
		return CertificatePair{}, errors.New("incomplete node rotation inputs")
	}
	root, _, _, err := authority(ctx, sqlcgen.New(tx))
	if err != nil {
		return CertificatePair{}, err
	}
	now := time.Now()
	t, err := templateFor(in.Name, now, 365*24*time.Hour)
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
