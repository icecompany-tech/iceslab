package app

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/httpjson"
)

type hysteriaTLSWriter struct {
	pool  *pgxpool.Pool
	queue interface {
		EnqueueInboundSync(context.Context, pgx.Tx, uuid.UUID) error
	}
}

func registerHysteriaTLSRotate(api huma.API, w hysteriaTLSWriter) {
	type input struct {
		ID string `path:"id"`
	}
	huma.Register(api, huma.Operation{OperationID: "rotateNodeHysteriaTLS", Method: http.MethodPost, Path: "/api/nodes/{id}/hysteria-tls/rotate", Tags: []string{"nodes"}}, func(ctx context.Context, in *input) (*struct{ Body map[string]any }, error) {
		id, err := uuid.Parse(in.ID)
		if err != nil {
			return nil, httpjson.Refused(400, kernel.Refuse("VALIDATION_ERROR", "invalid node id"))
		}
		var out map[string]any
		err = pgx.BeginTxFunc(ctx, w.pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
			var address string
			if err := tx.QueryRow(ctx, `SELECT address FROM nodes WHERE id=$1 AND deleted_at IS NULL FOR UPDATE`, id).Scan(&address); err != nil {
				return fmt.Errorf("load Hysteria node address: %w", err)
			}
			host := hysteriaIP(address)
			if host == "" {
				return kernel.Refuse("HYSTERIA_TLS_NOT_SELF_SIGNED", "node address does not use a self-signed certificate")
			}
			certPEM, keyPEM, fingerprint, created, e := mintHysteriaTLS(host)
			if e != nil {
				return e
			}
			stored, _ := json.Marshal(map[string]string{"certPem": certPEM, "keyPem": keyPEM, "host": host, "certSha256": fingerprint, "createdAt": created.Format(time.RFC3339Nano)})
			if _, e = tx.Exec(ctx, `UPDATE nodes SET hysteria_tls=$2::jsonb, link_changed_at=now(), updated_at=now() WHERE id=$1`, id, stored); e != nil {
				return fmt.Errorf("save Hysteria certificate: %w", e)
			}
			if w.queue != nil {
				if e = w.queue.EnqueueInboundSync(ctx, tx, id); e != nil {
					return fmt.Errorf("schedule Hysteria refresh: %w", e)
				}
			}
			out = map[string]any{"certSha256": fingerprint, "host": host, "createdAt": created.Format(time.RFC3339Nano)}
			return nil
		})
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, httpjson.MissingID("Node", in.ID)
		}
		if err != nil {
			return nil, fmt.Errorf("update Hysteria certificate: %w", err)
		}
		return &struct{ Body map[string]any }{Body: map[string]any{"hysteriaTls": out}}, nil
	})
}

func hysteriaIP(address string) string {
	host := strings.ToLower(strings.TrimSpace(address))
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	host = strings.TrimSuffix(strings.TrimPrefix(host, "["), "]")
	if net.ParseIP(host) == nil {
		return ""
	}
	return host
}

// Initialize the first native IP binding in the same transaction as its
// delivery job. Existing pins can only be replaced by explicit rotation.
func ensureHysteriaTLS(ctx context.Context, tx pgx.Tx, id uuid.UUID) error {
	var address string
	var missing bool
	if err := tx.QueryRow(ctx, `SELECT address, hysteria_tls IS NULL FROM nodes WHERE id=$1 AND deleted_at IS NULL FOR UPDATE`, id).Scan(&address, &missing); err != nil {
		return fmt.Errorf("check node certificate: %w", err)
	}
	host := hysteriaIP(address)
	if !missing || host == "" {
		return nil
	}
	cert, key, fingerprint, created, err := mintHysteriaTLS(host)
	if err != nil {
		return err
	}
	stored, err := json.Marshal(map[string]string{"certPem": cert, "keyPem": key, "host": host, "certSha256": fingerprint, "createdAt": created.Format(time.RFC3339Nano)})
	if err != nil {
		return fmt.Errorf("encode Hysteria certificate: %w", err)
	}
	_, err = tx.Exec(ctx, `UPDATE nodes SET hysteria_tls=$2::jsonb,link_changed_at=now(),updated_at=now() WHERE id=$1 AND hysteria_tls IS NULL`, id, stored)
	if err != nil {
		return fmt.Errorf("initialize Hysteria certificate: %w", err)
	}
	return nil
}

func mintHysteriaTLS(host string) (certPEM, keyPEM, fingerprint string, created time.Time, err error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return
	}
	created = time.Now().UTC()
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 128))
	if err != nil {
		return
	}
	tpl := &x509.Certificate{SerialNumber: serial, Subject: pkix.Name{CommonName: host}, NotBefore: created.Add(-time.Hour), NotAfter: created.Add(10 * 365 * 24 * time.Hour), KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}, BasicConstraintsValid: true, DNSNames: nil}
	if ip := net.ParseIP(host); ip != nil {
		tpl.IPAddresses = []net.IP{ip}
	} else {
		tpl.DNSNames = []string{host}
	}
	der, err := x509.CreateCertificate(rand.Reader, tpl, tpl, &key.PublicKey, key)
	if err != nil {
		return
	}
	priv, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return
	}
	certPEM = string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}))
	keyPEM = string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: priv}))
	sum := sha256.Sum256(der)
	fingerprint = fmt.Sprintf("%x", sum[:])
	return
}
