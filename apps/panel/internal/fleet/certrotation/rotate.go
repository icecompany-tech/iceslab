// Package certrotation coordinates the safe node certificate rotation order.
package certrotation

import (
	"context"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
)

var ErrNotFound = errors.New("node not found")

type Node struct {
	ID      uuid.UUID
	Name    string
	Address string
}

type Pair struct{ CertPEM, KeyPEM string }

type Presented interface {
	PresentedCertificate(context.Context, uuid.UUID) (*x509.Certificate, error)
	RotateCertificate(context.Context, uuid.UUID, string, string) (RotateReply, error)
	ConfirmCertificate(context.Context, uuid.UUID, string) error
}

type RotateReply struct {
	Fingerprint string
	ConfirmBy   time.Time
}

type Issuer interface {
	Issue(context.Context, Node, []string) (Pair, error)
}

type Store interface {
	Node(context.Context, uuid.UUID) (Node, error)
	SaveCertificate(context.Context, uuid.UUID, time.Time) error
}

type Rotator struct {
	Store  Store
	Issuer Issuer
	Agent  Presented
}

func (r Rotator) Rotate(ctx context.Context, id uuid.UUID) (string, time.Time, error) {
	n, err := r.Store.Node(ctx, id)
	if err != nil {
		return "", time.Time{}, fmt.Errorf("load node for certificate rotation: %w", err)
	}
	leaf, err := r.Agent.PresentedCertificate(ctx, id)
	if err != nil {
		return "", time.Time{}, fmt.Errorf("read presented certificate: %w", err)
	}
	sans := append([]string{}, leaf.DNSNames...)
	for _, ip := range leaf.IPAddresses {
		sans = append(sans, ip.String())
	}
	pair, err := r.Issuer.Issue(ctx, n, sans)
	if err != nil {
		return "", time.Time{}, fmt.Errorf("issue replacement certificate: %w", err)
	}
	reply, err := r.Agent.RotateCertificate(ctx, id, pair.CertPEM, pair.KeyPEM)
	if err != nil {
		return "", time.Time{}, fmt.Errorf("send replacement certificate: %w", err)
	}
	if reply.Fingerprint == "" {
		return "", time.Time{}, errors.New("agent returned empty certificate fingerprint")
	}
	if err = r.Agent.ConfirmCertificate(ctx, id, reply.Fingerprint); err != nil {
		return "", time.Time{}, fmt.Errorf("confirm replacement certificate: %w", err)
	}
	cert, err := x509Cert(pair.CertPEM)
	if err != nil {
		return "", time.Time{}, fmt.Errorf("parse replacement certificate: %w", err)
	}
	if err = r.Store.SaveCertificate(ctx, id, cert.NotAfter); err != nil {
		return "", time.Time{}, fmt.Errorf("save replacement certificate: %w", err)
	}
	return reply.Fingerprint, cert.NotAfter, nil
}

func x509Cert(pemText string) (*x509.Certificate, error) {
	block, _ := pem.Decode([]byte(pemText))
	if block == nil {
		return nil, errors.New("invalid rotated certificate")
	}
	cert, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		return nil, fmt.Errorf("parse certificate DER: %w", err)
	}
	return cert, nil
}
