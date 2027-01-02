package certrotation

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"math/big"
	"testing"
	"time"

	"github.com/google/uuid"
)

type fakeStore struct {
	node  Node
	saved time.Time
}

func (s *fakeStore) Node(context.Context, uuid.UUID) (Node, error) { return s.node, nil }
func (s *fakeStore) SaveCertificate(_ context.Context, _ uuid.UUID, at time.Time) error {
	s.saved = at
	return nil
}

type fakeIssuer struct{ pair Pair }

func (i *fakeIssuer) Issue(context.Context, Node, []string) (Pair, error) { return i.pair, nil }

type fakeAgent struct {
	leaf       *x509.Certificate
	confirmed  bool
	confirmErr error
}

func (a *fakeAgent) PresentedCertificate(context.Context, uuid.UUID) (*x509.Certificate, error) {
	return a.leaf, nil
}
func (a *fakeAgent) RotateCertificate(context.Context, uuid.UUID, string, string) (RotateReply, error) {
	return RotateReply{Fingerprint: "abc123", ConfirmBy: time.Now().Add(time.Minute)}, nil
}
func (a *fakeAgent) ConfirmCertificate(context.Context, uuid.UUID, string) error {
	a.confirmed = true
	return a.confirmErr
}

func testCertificate(t *testing.T) string {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 1024)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "node"}, DNSNames: []string{"node.example"}, NotBefore: now.Add(-time.Minute), NotAfter: now.Add(time.Hour)}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}))
}

func TestRotateConfirmsBeforePersisting(t *testing.T) {
	id := uuid.New()
	store := &fakeStore{node: Node{ID: id, Name: "n", Address: "203.0.113.10"}}
	agent := &fakeAgent{leaf: &x509.Certificate{DNSNames: []string{"node.example"}}}
	rotator := Rotator{Store: store, Issuer: &fakeIssuer{pair: Pair{CertPEM: testCertificate(t), KeyPEM: "key"}}, Agent: agent}

	fingerprint, notAfter, err := rotator.Rotate(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	if fingerprint != "abc123" || notAfter.IsZero() || !agent.confirmed || !store.saved.Equal(notAfter) {
		t.Fatalf("unexpected rotation result: fingerprint=%q notAfter=%v confirmed=%v saved=%v", fingerprint, notAfter, agent.confirmed, store.saved)
	}
}

func TestRotateDoesNotPersistAfterConfirmationFailure(t *testing.T) {
	id := uuid.New()
	store := &fakeStore{node: Node{ID: id}}
	agent := &fakeAgent{leaf: &x509.Certificate{}, confirmErr: errors.New("rejected")}
	rotator := Rotator{Store: store, Issuer: &fakeIssuer{pair: Pair{CertPEM: testCertificate(t)}}, Agent: agent}
	if _, _, err := rotator.Rotate(context.Background(), id); err == nil {
		t.Fatal("expected confirmation failure")
	}
	if !store.saved.IsZero() {
		t.Fatal("certificate persisted after confirmation failure")
	}
}
