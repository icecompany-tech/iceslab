package server

import (
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/node/internal/awgports"
	"github.com/icecompany-tech/iceslab/apps/node/internal/nativegre"
)

func TestAWGPortLookupClient(t *testing.T) {
	p, _ := shutdownTLS(t)
	next, second := shutdownTLS(t)
	leaf, _ := x509.ParseCertificate(second.Certificates[0].Certificate[0])
	panel, pair := shutdownTLS(t)
	p.CACertPem += next.CACertPem + panel.CACertPem
	p.NodeID = uuid.NewString()
	cfg := Config{Payload: p}
	var e error
	cfg.Certs, e = (&Server{cfg: cfg}).certs()
	if e != nil {
		t.Fatal("test certificate store")
	}
	cfg.portLocal.node = uuid.MustParse(p.NodeID)
	cfg.portLocal.generation = uuid.New()
	roots := x509.NewCertPool()
	roots.AppendCertsFromPEM([]byte(p.CACertPem))
	key := awgports.ReservationRef{ID: uuid.New(), Version: 2}
	var hits atomic.Int32
	s := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var q struct {
			Node, Generation, Reservation, Nonce uuid.UUID
			Version                              int64
		}
		if json.NewDecoder(r.Body).Decode(&q) != nil || q.Node != cfg.portLocal.node || q.Generation != cfg.portLocal.generation || q.Reservation != key.ID || q.Version != key.Version || q.Nonce == uuid.Nil {
			t.Error("query not bound to local identity")
		}
		if hits.Add(1) == 1 {
			fp, _, err := cfg.Certs.Rotate(next.NodeCertPem, next.NodeKeyPem)
			if err != nil || cfg.Certs.Confirm(fp) != nil {
				t.Error("rotation failed")
			}
		} else if !r.TLS.PeerCertificates[0].Equal(leaf) {
			t.Error("old certificate reused")
		}
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(409)
	}))
	s.Config.ErrorLog = log.New(io.Discard, "", 0)
	s.TLS = &tls.Config{MinVersion: tls.VersionTLS13, Certificates: pair.Certificates, ClientAuth: tls.RequireAndVerifyClientCert, ClientCAs: roots}
	s.StartTLS()
	defer s.Close()
	addr, pin := s.Listener.Addr().String(), panel.PanelClientFingerprint
	for _, bad := range []string{"0.0.0.0:22", "192.0.2.1:123", "127.0.0.1:0", "localhost:443", "[::ffff:127.0.0.1]:123", "https://" + addr} {
		if _, err := lookupForExit(&cfg, bad, pin); err == nil {
			t.Fatal("unsafe target")
		}
	}
	for _, bad := range []string{"", strings.Repeat("0", 64), strings.ToUpper(pin), " " + pin} {
		if _, err := lookupForExit(&cfg, addr, bad); err == nil {
			t.Fatal("unsafe pin")
		}
	}
	wrong, err := lookupForExit(&cfg, addr, strings.Repeat("1", 64))
	if err != nil {
		t.Fatal("control setup")
	}
	if _, err = wrong(t.Context(), key); err != nativegre.ErrNativeGREUnready || hits.Load() != 0 {
		t.Fatal("wrong server reached HTTP")
	}
	read, err := lookupForExit(&cfg, addr, pin)
	if err != nil {
		t.Fatal("trusted target")
	}
	if _, err = read(t.Context(), key); err != nativegre.ErrNativeGREUnready || hits.Load() != 1 {
		t.Fatal("in-flight rotation not detected")
	}
	if _, err = read(t.Context(), key); err != nativegre.ErrPortLookupDenied || hits.Load() != 2 {
		t.Fatal("fresh observation after rotation")
	}
	if ConfigurePanelPortInstallation(&cfg, nil, addr, pin) == nil || cfg.portInstaller != nil {
		t.Fatal("unrecovered exit")
	}
}
