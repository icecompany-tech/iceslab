package server

import (
	"bytes"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/node/internal/core"
	"github.com/icecompany-tech/iceslab/apps/node/internal/core/amneziawg"
	"github.com/icecompany-tech/iceslab/apps/node/internal/payload"
)

func TestAWGDevicesTwoBindingScope(t *testing.T) {
	dir := t.TempDir()
	logger := slog.New(slog.DiscardHandler)
	profileA, bindingA := uuid.MustParse(awgHTTPProfile), uuid.MustParse(awgHTTPDefault)
	profileB, bindingB := uuid.MustParse("aaaaaaaa-0000-4000-8000-000000000006"), uuid.MustParse(awgHTTPBinding)
	other := uuid.MustParse("aaaaaaaa-0000-4000-8000-000000000007")
	base, err := NewAWGDevicesConfig(profileA, bindingA, amneziawg.Config{
		Inbound: amneziawg.InboundConfig{Interface: "awg0"}, MultiDevice: true, ConfigPath: filepath.Join(dir, "awg0.conf"),
	}, logger)
	if err != nil {
		t.Fatal(err)
	}
	if opt, err := (*AWGDevicesConfig)(nil).WithSecondBinding(profileB, bindingB); opt != nil || !errors.Is(err, errAWGDevicesOptIn) {
		t.Fatal("accepted second binding on a nil configuration")
	}
	for _, pair := range [][2]uuid.UUID{
		{uuid.Nil, uuid.Nil}, {uuid.Nil, bindingB}, {profileB, uuid.Nil},
		{profileA, bindingA}, {profileA, bindingB}, {profileB, bindingA},
		{bindingA, bindingB}, {profileB, profileA},
	} {
		if opt, err := base.WithSecondBinding(pair[0], pair[1]); opt != nil || !errors.Is(err, errAWGDevicesOptIn) {
			t.Fatal("accepted an incomplete or overlapping second binding")
		}
	}
	dual, err := base.WithSecondBinding(profileB, bindingB)
	if err != nil || dual == base || dual.Adapter() != base.Adapter() {
		t.Fatal("expected an independent scope on the same adapter")
	}
	if opt, err := dual.WithSecondBinding(other, uuid.MustParse(awgHTTPDevice)); opt != nil || !errors.Is(err, errAWGDevicesOptIn) {
		t.Fatal("accepted a third binding")
	}
	a := base.Adapter()
	configureAWGHTTPTestBindings(t, a)
	leaf := &x509.Certificate{Raw: []byte("synthetic panel leaf")}
	pin := sha256.Sum256(leaf.Raw)
	cfg := Config{Logger: logger, Payload: &payload.Payload{PanelClientFingerprint: hex.EncodeToString(pin[:])},
		Adapters: []core.CoreAdapter{a}, AWGDevices: base}
	single, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	changed := *dual
	changed.ProfileID = profileB
	cfg.AWGDevices = &changed
	if s, err := New(cfg); s != nil || !errors.Is(err, errAWGDevicesOptIn) {
		t.Fatal("New accepted an overlap introduced after WithSecondBinding")
	}
	cfg.AWGDevices = dual
	s, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	dual.ProfileID = other
	dual.second.profileID = other
	mux := s.routes()
	post := func(h http.Handler, raw []byte, want int) []byte {
		t.Helper()
		r := httptest.NewRequest(http.MethodPost, awgDevicesReconcilePath, bytes.NewReader(raw))
		r.TLS = &tls.ConnectionState{HandshakeComplete: true, PeerCertificates: []*x509.Certificate{leaf}, VerifiedChains: [][]*x509.Certificate{{leaf}}}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != want {
			t.Fatalf("status = %d, want %d", w.Code, want)
		}
		return w.Body.Bytes()
	}
	read := func(name string) []byte {
		t.Helper()
		b, err := os.ReadFile(filepath.Join(dir, name+".conf"))
		if err != nil {
			t.Fatal("read synthetic AWG configuration")
		}
		return b
	}
	body := func(profile, binding uuid.UUID, version int64, devices []map[string]string) []byte {
		t.Helper()
		return awgHTTPTestBodyForAdapter(t, a, profile.String(), binding.String(), version, devices)
	}
	ack := func(raw []byte, profile, binding uuid.UUID, version int64) {
		t.Helper()
		var got awgDevicesReceipt
		digest := sha256.Sum256(raw)
		want := awgDevicesReceipt{OK: true, UserID: uuid.MustParse(awgHTTPUser), ProfileID: profile, BindingID: binding,
			Version: version, Digest: hex.EncodeToString(digest[:])}
		if err := json.Unmarshal(post(mux, raw, http.StatusOK), &got); err != nil || got != want {
			t.Fatal("receipt does not identify the applied binding and exact request")
		}
	}
	devicesA, devicesB := awgHTTPTestDevices(), awgHTTPTestDevices()
	devicesA[0]["allowedIp"] = "10.66.66.42"
	devicesA[0]["publicKey"] = awgHTTPTestKey(9)
	keyA, keyB := []byte(devicesA[0]["publicKey"]), []byte(devicesB[0]["publicKey"])
	applyA, applyB := body(profileA, bindingA, 1, devicesA), body(profileB, bindingB, 1, devicesB)
	empty := []map[string]string{}
	post(single.routes(), applyB, http.StatusForbidden)
	for _, binding := range []uuid.UUID{bindingA, bindingB} {
		post(mux, body(other, binding, 1, empty), http.StatusForbidden)
	}
	initialB := read("awg3")
	ack(applyA, profileA, bindingA, 1)
	afterA := read("awg0")
	if !bytes.Contains(afterA, keyA) || !bytes.Equal(initialB, read("awg3")) {
		t.Fatal("the first grant changed the other interface")
	}
	ack(applyB, profileB, bindingB, 1)
	afterB := read("awg3")
	if !bytes.Contains(afterB, keyB) || bytes.Contains(afterB, keyA) || !bytes.Equal(afterA, read("awg0")) {
		t.Fatal("the second grant crossed interfaces")
	}
	post(mux, body(profileA, bindingB, 2, devicesB), http.StatusForbidden)
	post(mux, body(profileB, bindingA, 2, devicesA), http.StatusForbidden)
	post(mux, body(profileA, bindingB, 2, empty), http.StatusForbidden)
	post(mux, body(profileB, bindingA, 2, empty), http.StatusForbidden)
	if !bytes.Equal(afterA, read("awg0")) || !bytes.Equal(afterB, read("awg3")) {
		t.Fatal("a crossed pair changed a peer")
	}
	ack(body(profileA, bindingA, 2, empty), profileA, bindingA, 2)
	if bytes.Contains(read("awg0"), keyA) || !bytes.Equal(afterB, read("awg3")) {
		t.Fatal("the first withdrawal changed the other interface or retained its peer")
	}
	ack(body(profileB, bindingB, 2, empty), profileB, bindingB, 2)
	if bytes.Contains(read("awg3"), keyB) {
		t.Fatal("the second withdrawal retained its peer")
	}
}
