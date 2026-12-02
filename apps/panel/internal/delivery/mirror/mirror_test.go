package mirror_test

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"errors"
	"io"
	"log/slog"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/mirror"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/snapshot"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/contract"
)

var at = time.Date(2026, 11, 10, 12, 0, 0, 0, time.UTC)

type source struct{ users []contract.UserRecord }

func (s *source) records(context.Context) (snapshot.Snapshot, error) {
	return snapshot.Snapshot{Users: s.users, Squads: []contract.SquadRecord{{ID: "s1", Name: "All"}}}, nil
}

func anna() contract.UserRecord {
	return contract.UserRecord{ID: "u1", Username: "anna", TokenSHA256: strings.Repeat("ab", 32), Status: "active",
		EnabledProtocols: []string{}, SquadIDs: []string{}}
}

func TestHostGrantsStayWithinOneMembership(t *testing.T) {
	m := mirror.New(kernel.FixedClock(at))
	u := anna()
	u.SquadIDs = []string{"a", "b", "legacy", "missing", "partial"}
	s := snapshot.Snapshot{
		Users: []contract.UserRecord{u},
		Squads: []contract.SquadRecord{
			{ID: "a", HostGrant: &contract.SquadHostGrant{ProfileIDs: []string{"p"}, HostIDs: []string{"h1"}}},
			{ID: "b", HostGrant: &contract.SquadHostGrant{ProfileIDs: []string{"q"}, HostIDs: []string{"h2"}}},
			{ID: "legacy"},
			{ID: "partial", HostGrant: &contract.SquadHostGrant{ProfileIDs: []string{"p"}}},
			{ID: "other", HostGrant: &contract.SquadHostGrant{ProfileIDs: []string{"p"}, HostIDs: []string{}}},
		},
	}
	m.Apply("narrowed", s, nil)
	before, ok := m.Lookup(u.TokenSHA256)
	if !ok {
		t.Fatal("missing subscriber")
	}
	before.User.SquadIDs[0] = "other"
	if !slices.Equal(before.HostGrantingSquads("p", "h1"), []string{"a"}) {
		t.Fatal("lost the granting membership")
	}
	missing, ok := m.Lookup("unknown")
	if ok || len(missing.HostGrantingSquads("p", "h1")) != 0 {
		t.Fatal("granted unknown subscriber")
	}
	for _, c := range [][2]string{{"p", "h2"}, {"unknown", "h1"}, {"", "h1"}, {"p", ""}} {
		if got := before.HostGrantingSquads(c[0], c[1]); len(got) != 0 {
			t.Fatalf("unexpected granting squads: %v", got)
		}
	}
	// A complete, explicitly empty host list widens B only for its own profiles.
	s.Squads[1].HostGrant = &contract.SquadHostGrant{ProfileIDs: []string{"p"}, HostIDs: []string{}}
	m.Apply("open-b", s, nil)
	current, ok := m.Lookup(u.TokenSHA256)
	if !ok {
		t.Fatal("missing subscriber after new snapshot")
	}
	if len(before.HostGrantingSquads("p", "h2")) != 0 {
		t.Fatal("in-flight lookup changed snapshot")
	}
	if !slices.Equal(current.HostGrantingSquads("p", "h1"), []string{"a", "b"}) {
		t.Fatal("both granting squads are needed for later cascade restrictions")
	}
	if !slices.Equal(current.HostGrantingSquads("p", "h2"), []string{"b"}) {
		t.Fatal("missing unrestricted membership")
	}
	m.Apply("old", snapshot.Snapshot{Users: s.Users, Squads: []contract.SquadRecord{{ID: "b"}}}, nil)
	old, ok := m.Lookup(u.TokenSHA256)
	if !ok || len(old.HostGrantingSquads("p", "h2")) != 0 {
		t.Fatal("older snapshot kept stale grants")
	}
}

func TestAnUnknownFormatKeepsWhatIsHeldAndRaisesTheAlarm(t *testing.T) {
	m := mirror.New(kernel.FixedClock(at))
	m.Apply("fp1", snapshot.Snapshot{Format: 1, BuiltAt: at, Users: []contract.UserRecord{anna()}}, nil)
	m.Apply("fp2", snapshot.Snapshot{}, errors.Join(snapshot.ErrUnknownFormat, errors.New("2")))
	if _, ok := m.ByToken(anna().TokenSHA256); !ok {
		t.Fatal("the held snapshot was dropped")
	}
	if s := m.State(); s.Fingerprint != "fp1" || s.Alarm == "" {
		t.Fatalf("%+v", s)
	}
	m.Apply("fp3", snapshot.Snapshot{}, snapshot.ErrBroken)
	if s := m.State(); s.Fingerprint != "fp1" {
		t.Fatalf("a broken stream replaced the snapshot: %+v", s)
	}
	m.Apply("fp4", snapshot.Snapshot{Format: 1, BuiltAt: at}, nil)
	if _, ok := m.ByToken(anna().TokenSHA256); ok {
		t.Fatal("a user gone from the new snapshot is still served")
	}
	if s := m.State(); s.Alarm != "" || s.Fingerprint != "fp4" {
		t.Fatalf("a readable snapshot clears the alarm: %+v", s)
	}
}

// pki is a CA with a server pair for 127.0.0.1 and a client pair, and a stranger:
// a client pair of another CA.
type pki struct {
	pool           *x509.CertPool
	server, client tls.Certificate
	stranger       tls.Certificate
}

func issue(t *testing.T, ca *x509.Certificate, caKey *ecdsa.PrivateKey, cn string, server bool) tls.Certificate {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(time.Now().UnixNano()), Subject: pkix.Name{CommonName: cn},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		KeyUsage: x509.KeyUsageDigitalSignature,
	}
	if server {
		tmpl.ExtKeyUsage = []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}
		tmpl.IPAddresses = []net.IP{net.ParseIP("127.0.0.1")}
	} else {
		tmpl.ExtKeyUsage = []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, ca, &key.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}
}

func newCA(t *testing.T) (*x509.Certificate, *ecdsa.PrivateKey) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "test ca"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	ca, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	return ca, key
}

func newPKI(t *testing.T) pki {
	t.Helper()
	ca, caKey := newCA(t)
	other, otherKey := newCA(t)
	p := pki{pool: x509.NewCertPool()}
	p.pool.AddCert(ca)
	p.server = issue(t, ca, caKey, "api", true)
	p.client = issue(t, ca, caKey, "sub", false)
	p.stranger = issue(t, other, otherKey, "stranger", false)
	return p
}

func stand(t *testing.T, users []contract.UserRecord) (*httptest.Server, *snapshot.Publisher, pki) {
	t.Helper()
	keys := newPKI(t)
	pub := snapshot.NewPublisher((&source{users: users}).records, kernel.FixedClock(at))
	if _, err := pub.Rebuild(context.Background()); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewUnstartedServer(snapshot.Handler(pub, 200*time.Millisecond))
	srv.TLS = &tls.Config{
		MinVersion: tls.VersionTLS13, Certificates: []tls.Certificate{keys.server},
		ClientCAs: keys.pool, ClientAuth: tls.RequireAndVerifyClientCert,
	}
	srv.StartTLS()
	t.Cleanup(srv.Close)
	return srv, pub, keys
}

func client(keys pki, cert tls.Certificate) *http.Client {
	return &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{
		DisableCompression: true,
		TLSClientConfig:    &tls.Config{MinVersion: tls.VersionTLS13, RootCAs: keys.pool, Certificates: []tls.Certificate{cert}},
	}}
}

func TestSubPullsTheSnapshotOverMutualTLS(t *testing.T) {
	srv, _, keys := stand(t, []contract.UserRecord{anna()})
	m := mirror.New(kernel.FixedClock(at))
	puller := mirror.NewPuller(client(keys, keys.client), srv.URL, m, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err := puller.Once(context.Background()); err != nil {
		t.Fatal(err)
	}
	u, ok := m.ByToken(anna().TokenSHA256)
	if !ok || u.Username != "anna" {
		t.Fatalf("%+v %v", u, ok)
	}
	// Nothing new: the long poll ends with 304 and the mirror stays.
	fp := m.Fingerprint()
	if err := puller.Once(context.Background()); err != nil {
		t.Fatal(err)
	}
	if m.Fingerprint() != fp {
		t.Fatal("a 304 changed the mirror")
	}
}

func TestAStrangerAndAClientWithoutACertificateAreRefused(t *testing.T) {
	srv, _, keys := stand(t, []contract.UserRecord{anna()})
	for name, c := range map[string]*http.Client{
		"other CA": client(keys, keys.stranger),
		"no certificate": {Timeout: 5 * time.Second, Transport: &http.Transport{
			TLSClientConfig: &tls.Config{MinVersion: tls.VersionTLS13, RootCAs: keys.pool},
		}},
	} {
		m := mirror.New(kernel.FixedClock(at))
		err := mirror.NewPuller(c, srv.URL, m, slog.New(slog.NewTextHandler(io.Discard, nil))).Once(context.Background())
		if err == nil {
			t.Errorf("%s: pulled the snapshot", name)
		}
		if m.State().Users != 0 {
			t.Errorf("%s: the mirror holds users", name)
		}
	}
}

func TestANewerFormatHeaderRaisesTheAlarmWithoutReadingTheBody(t *testing.T) {
	keys := newPKI(t)
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("ETag", `"new"`)
		w.Header().Set(snapshot.FormatHeader, "2")
		_, _ = w.Write([]byte("not even gzip"))
	}))
	srv.TLS = &tls.Config{MinVersion: tls.VersionTLS13, Certificates: []tls.Certificate{keys.server}, ClientCAs: keys.pool, ClientAuth: tls.RequireAndVerifyClientCert}
	srv.StartTLS()
	defer srv.Close()
	m := mirror.New(kernel.FixedClock(at))
	m.Apply("old", snapshot.Snapshot{Format: 1, BuiltAt: at, Users: []contract.UserRecord{anna()}}, nil)
	err := mirror.NewPuller(client(keys, keys.client), srv.URL, m, slog.New(slog.NewTextHandler(io.Discard, nil))).Once(context.Background())
	if !errors.Is(err, snapshot.ErrUnknownFormat) {
		t.Fatalf("%v", err)
	}
	if s := m.State(); s.Fingerprint != "old" || s.Alarm == "" || s.Users != 1 {
		t.Fatalf("%+v", s)
	}
}
