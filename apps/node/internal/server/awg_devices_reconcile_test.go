package server

import (
	"bytes"
	"crypto/ecdh"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/node/internal/core/amneziawg"
	"github.com/icecompany-tech/iceslab/apps/node/internal/payload"
)

func (s *Server) registerAWGDevicesReconcile(mux *http.ServeMux, profileID, bindingID uuid.UUID, adapter *amneziawg.Adapter) error {
	if mux == nil || profileID == uuid.Nil || bindingID == uuid.Nil || adapter == nil {
		return errAWGDevicesBody
	}
	mux.HandleFunc(awgDevicesReconcilePath, s.awgDevicesReconcileHandler([2]awgDevicesBinding{{profileID: profileID, bindingID: bindingID}}, adapter))
	return nil
}

const (
	awgHTTPUser    = "aaaaaaaa-0000-4000-8000-000000000001"
	awgHTTPProfile = "aaaaaaaa-0000-4000-8000-000000000002"
	awgHTTPBinding = "aaaaaaaa-0000-4000-8000-000000000003"
	awgHTTPDefault = "aaaaaaaa-0000-4000-8000-000000000004"
	awgHTTPDevice  = "aaaaaaaa-0000-4000-8000-000000000005"
)

func awgHTTPTestKey(first byte) string {
	var b [32]byte
	b[0] = first
	return base64.StdEncoding.EncodeToString(b[:])
}

func awgHTTPTestDevices() []map[string]string {
	return []map[string]string{{"deviceId": awgHTTPDevice, "publicKey": awgHTTPTestKey(4), "allowedIp": "10.67.67.42"}}
}

func awgHTTPTestBody(t *testing.T, profile, binding string, version int64, devices []map[string]string) []byte {
	t.Helper()
	payload := map[string]any{"userId": awgHTTPUser, "profileId": profile, "bindingId": binding,
		"version": version, "devices": devices}
	if len(devices) > 0 {
		payload["bindingDigest"] = strings.Repeat("a", 64)
	}
	out, err := json.Marshal(payload)
	if err != nil {
		t.Fatal("build synthetic request")
	}
	return out
}

func awgHTTPTestBodyForAdapter(t *testing.T, a *amneziawg.Adapter, profile, binding string, version int64, devices []map[string]string) []byte {
	t.Helper()
	raw := awgHTTPTestBody(t, profile, binding, version, devices)
	if len(devices) == 0 {
		return raw
	}
	digest, err := a.BindingDigestForBinding(binding)
	if err != nil {
		t.Fatal("compute synthetic binding digest")
	}
	var payload map[string]any
	if err := json.Unmarshal(raw, &payload); err != nil {
		t.Fatal("decode synthetic request")
	}
	payload["bindingDigest"] = digest
	out, err := json.Marshal(payload)
	if err != nil {
		t.Fatal("encode synthetic request")
	}
	return out
}

func TestAWGDevicesReconcileStrictBody(t *testing.T) {
	valid := string(awgHTTPTestBody(t, awgHTTPProfile, awgHTTPBinding, 1, awgHTTPTestDevices()))
	device, err := json.Marshal(awgHTTPTestDevices()[0])
	if err != nil {
		t.Fatal("build synthetic device")
	}
	duplicateKey := strings.Replace(string(device), awgHTTPDevice, awgHTTPDefault, 1)
	duplicateKey = strings.Replace(duplicateKey, "10.67.67.42", "10.67.67.43", 1)
	tooMany := strings.Replace(valid, string(device), strings.Repeat(string(device)+",", 256)+string(device), 1)
	for label, raw := range map[string]string{
		"unknown":         strings.Replace(valid, "{", `{"extra":1,`, 1),
		"duplicate":       strings.Replace(valid, "{", `{"version":2,`, 1),
		"missing":         strings.Replace(valid, `"version":1`, `"Version":1`, 1),
		"null":            strings.Replace(valid, "["+string(device)+"]", "null", 1),
		"array required":  strings.Replace(valid, "["+string(device)+"]", "{}", 1),
		"duplicate child": strings.Replace(valid, `"deviceId":`, `"allowedIp":"10.67.67.1","deviceId":`, 1),
		"unknown child":   strings.Replace(valid, `"deviceId":`, `"extra":0,"deviceId":`, 1),
		"uuid uppercase":  strings.Replace(valid, awgHTTPUser, strings.ToUpper(awgHTTPUser), 1),
		"uuid nil":        strings.Replace(valid, awgHTTPDevice, uuid.Nil.String(), 1),
		"ipv4 prefix":     strings.Replace(valid, "10.67.67.42", "10.67.67.42/32", 1),
		"ipv6 mapped":     strings.Replace(valid, "10.67.67.42", "::ffff:10.67.67.42", 1),
		"key line break":  strings.Replace(valid, awgHTTPTestKey(4), `\n`+awgHTTPTestKey(4), 1),
		"key short":       strings.Replace(valid, awgHTTPTestKey(4), "AAAA", 1),
		"revision zero":   strings.Replace(valid, `"version":1`, `"version":0`, 1),
		"revision float":  strings.Replace(valid, `"version":1`, `"version":1.0`, 1),
		"revision limit":  strings.Replace(valid, `"version":1`, `"version":9223372036854775808`, 1),
		"duplicate peer":  strings.Replace(valid, string(device), string(device)+","+string(device), 1),
		"duplicate key":   strings.Replace(valid, string(device), string(device)+","+duplicateKey, 1),
		"too many":        tooMany,
		"trailing":        valid + "{}",
	} {
		t.Run(label, func(t *testing.T) {
			if _, err := decodeAWGDevices([]byte(raw)); err == nil {
				t.Fatal("invalid snapshot accepted")
			}
		})
	}
	for _, devices := range [][]map[string]string{awgHTTPTestDevices(), {}} {
		if _, err := decodeAWGDevices(awgHTTPTestBody(t, awgHTTPProfile, awgHTTPBinding, 9223372036854775807, devices)); err != nil {
			t.Fatal("valid snapshot rejected")
		}
	}
}

func TestAWGDevicesReconcilePSKHashStrict(t *testing.T) {
	devices := awgHTTPTestDevicesWithPSK(t, 1)
	body := awgHTTPTestBody(t, awgHTTPProfile, awgHTTPBinding, 1, devices)
	cmd, err := decodeAWGDevices(body)
	if err != nil || len(cmd.devices) != 1 || cmd.devices[0].PSKSHA256 != devices[0]["pskSha256"] {
		t.Fatal("valid PSK fingerprint was not decoded")
	}

	validHash := devices[0]["pskSha256"]
	for name, raw := range map[string][]byte{
		"null":       bytes.Replace(body, []byte(`"pskSha256":"`+validHash+`"`), []byte(`"pskSha256":null`), 1),
		"empty":      bytes.Replace(body, []byte(validHash), []byte(``), 1),
		"uppercase":  bytes.Replace(body, []byte(validHash), []byte(strings.ToUpper(validHash)), 1),
		"short":      bytes.Replace(body, []byte(validHash), []byte(validHash[:63]), 1),
		"non-hex":    bytes.Replace(body, []byte(validHash), []byte(strings.Repeat("g", 64)), 1),
		"all-zero":   bytes.Replace(body, []byte(validHash), []byte(strings.Repeat("0", 64)), 1),
		"raw-secret": bytes.Replace(body, []byte(`"pskSha256"`), []byte(`"psk"`), 1),
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := decodeAWGDevices(raw); err == nil {
				t.Fatal("invalid PSK fingerprint accepted")
			}
		})
	}

	duplicate := awgHTTPTestDevicesWithPSK(t, 2)
	duplicate[1]["pskSha256"] = duplicate[0]["pskSha256"]
	if _, err := decodeAWGDevices(awgHTTPTestBody(t, awgHTTPProfile, awgHTTPBinding, 1, duplicate)); err == nil {
		t.Fatal("duplicate PSK fingerprint accepted")
	}

	max := awgHTTPTestDevicesWithPSK(t, maxAWGDevices)
	maxBody := awgHTTPTestBody(t, awgHTTPProfile, awgHTTPBinding, 1, max)
	if len(maxBody) > maxAWGDevicesBody {
		t.Fatalf("256-device PSK snapshot exceeds body limit: %d", len(maxBody))
	}
	if _, err := decodeAWGDevices(maxBody); err != nil {
		t.Fatal("256-device PSK snapshot rejected")
	}
}

func awgHTTPTestDevicesWithPSK(t *testing.T, count int) []map[string]string {
	t.Helper()
	devices := make([]map[string]string, count)
	for i := range devices {
		keyDigest := sha256.Sum256([]byte(fmt.Sprintf("synthetic-psk-%03d", i)))
		publicDigest := sha256.Sum256([]byte(fmt.Sprintf("synthetic-public-%03d", i)))
		octet := (i % 254) + 1
		third := 67 + i/254
		devices[i] = map[string]string{
			"deviceId":  fmt.Sprintf("aaaaaaaa-0000-4000-8000-%012x", i+1),
			"publicKey": base64.StdEncoding.EncodeToString(publicDigest[:]),
			"allowedIp": fmt.Sprintf("10.67.%d.%d", third, octet),
			"pskSha256": hex.EncodeToString(keyDigest[:]),
		}
	}
	return devices
}

func TestAWGDevicesReconcileBindingDigestStrict(t *testing.T) {
	devices := awgHTTPTestDevices()
	makeBody := func(digest *string, list []map[string]string) []byte {
		t.Helper()
		payload := map[string]any{"userId": awgHTTPUser, "profileId": awgHTTPProfile, "bindingId": awgHTTPBinding,
			"version": 1, "devices": list}
		if digest != nil {
			payload["bindingDigest"] = *digest
		}
		body, err := json.Marshal(payload)
		if err != nil {
			t.Fatal("build digest test body")
		}
		return body
	}
	good := strings.Repeat("a", 64)
	badUpper := strings.ToUpper(good)
	for name, body := range map[string][]byte{
		"missing for devices": makeBody(nil, devices),
		"uppercase":           makeBody(&badUpper, devices),
		"short":               makeBody(ptrString(strings.Repeat("a", 63)), devices),
		"nonhex":              makeBody(ptrString(strings.Repeat("g", 64)), devices),
		"present on revoke":   makeBody(&good, []map[string]string{}),
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := decodeAWGDevices(body); err == nil {
				t.Fatal("invalid binding digest accepted")
			}
		})
	}
	if _, err := decodeAWGDevices(makeBody(nil, []map[string]string{})); err != nil {
		t.Fatalf("digest-free withdrawal rejected: %v", err)
	}
}

func TestAWGBindingDigestProtocolOneCompactJSON(t *testing.T) {
	in := amneziawg.InboundConfig{
		ListenPort: 51830, PrivateKey: awgHTTPTestKey(7), Address: "10.66.66.1/24",
		Jc: 4, Jmin: 40, Jmax: 70, S1: 72, S2: 56, S3: 32, S4: 16,
		H1: 100, H2: 200, H3: 300, H4: 400, I1: "", I2: "", I3: "", I4: "", I5: "",
	}
	private, err := base64.StdEncoding.Strict().DecodeString(in.PrivateKey)
	if err != nil {
		t.Fatal("decode synthetic private key")
	}
	key, err := ecdh.X25519().NewPrivateKey(private)
	if err != nil {
		t.Fatal("build synthetic private key")
	}
	public := base64.StdEncoding.EncodeToString(key.PublicKey().Bytes())
	shape := []any{1, in.ListenPort, public, in.Address, in.Jc, in.Jmin, in.Jmax,
		in.S1, in.S2, in.S3, in.S4, in.H1, in.H2, in.H3, in.H4,
		in.I1, in.I2, in.I3, in.I4, in.I5}
	compact, err := json.Marshal(shape)
	if err != nil {
		t.Fatal("marshal synthetic digest shape")
	}
	sum := sha256.Sum256(compact)
	want := hex.EncodeToString(sum[:])
	got, err := amneziawg.BindingDigestForInbound(in)
	if err != nil || got != want {
		t.Fatalf("protocol-one digest mismatch: got %q want %q", got, want)
	}
	if strings.Contains(string(compact), " ") {
		t.Fatal("digest shape is not compact JSON")
	}
}

func ptrString(value string) *string { return &value }

func TestAWGDevicesReconcilePinnedAndBindingScoped(t *testing.T) {
	a, dir := awgHTTPTestAdapter(t)
	cert := &x509.Certificate{Raw: []byte("synthetic panel leaf")}
	other := &x509.Certificate{Raw: []byte("synthetic other leaf")}
	pin := sha256.Sum256(cert.Raw)
	s := &Server{cfg: Config{Payload: &payload.Payload{PanelClientFingerprint: hex.EncodeToString(pin[:])}}}
	mux := http.NewServeMux()
	if err := s.registerAWGDevicesReconcile(mux, uuid.MustParse(awgHTTPProfile), uuid.MustParse(awgHTTPBinding), a); err != nil {
		t.Fatal("register isolated handler")
	}
	call := func(h http.Handler, method, path string, body []byte, leaf, verified *x509.Certificate) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(method, path, bytes.NewReader(body))
		if leaf != nil {
			r.TLS = &tls.ConnectionState{HandshakeComplete: true, PeerCertificates: []*x509.Certificate{leaf}}
			if verified != nil {
				r.TLS.VerifiedChains = [][]*x509.Certificate{{verified}}
			}
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if strings.Contains(w.Body.String(), awgHTTPTestKey(4)) || strings.Contains(w.Body.String(), "10.67.67.42") {
			t.Fatal("response exposes device material")
		}
		return w
	}
	read := func(name string) []byte {
		t.Helper()
		b, err := os.ReadFile(filepath.Join(dir, name+".conf"))
		if err != nil {
			t.Fatal("read synthetic configuration")
		}
		return b
	}
	expect := func(w *httptest.ResponseRecorder, code int) {
		t.Helper()
		if w.Code != code {
			t.Fatalf("status %d, want %d", w.Code, code)
		}
	}

	startDefault, startTarget := read("awg0"), read("awg3")
	body := append([]byte(" \n"), awgHTTPTestBodyForAdapter(t, a, awgHTTPProfile, awgHTTPBinding, 2, awgHTTPTestDevices())...)
	expect(call(s.routes(), http.MethodPost, awgDevicesReconcilePath, body, cert, cert), http.StatusNotFound)
	expect(call(mux, http.MethodPost, awgDevicesReconcilePath, body, nil, nil), http.StatusForbidden)
	expect(call(mux, http.MethodPost, awgDevicesReconcilePath, body, other, other), http.StatusForbidden)
	expect(call(mux, http.MethodPost, awgDevicesReconcilePath, body, cert, nil), http.StatusForbidden)
	expect(call(mux, http.MethodPost, awgDevicesReconcilePath+"?", body, cert, cert), http.StatusBadRequest)
	expect(call(mux, http.MethodGet, awgDevicesReconcilePath, body, cert, cert), http.StatusMethodNotAllowed)
	expect(call(mux, http.MethodPost, awgDevicesReconcilePath, bytes.Repeat([]byte(" "), maxAWGDevicesBody+1), cert, cert), http.StatusRequestEntityTooLarge)
	for _, scope := range [][2]string{{awgHTTPProfile, awgHTTPDefault}, {awgHTTPDefault, awgHTTPBinding}} {
		wrong := awgHTTPTestBodyForAdapter(t, a, scope[0], scope[1], 2, awgHTTPTestDevices())
		expect(call(mux, http.MethodPost, awgDevicesReconcilePath, wrong, cert, cert), http.StatusForbidden)
	}
	if !bytes.Equal(startTarget, read("awg3")) || !bytes.Equal(startDefault, read("awg0")) {
		t.Fatal("denied request changed a binding")
	}

	checkReceipt := func(body []byte, version int64) {
		t.Helper()
		w := call(mux, http.MethodPost, awgDevicesReconcilePath, body, cert, cert)
		expect(w, http.StatusOK)
		sum := sha256.Sum256(body)
		want := awgDevicesReceipt{OK: true, UserID: uuid.MustParse(awgHTTPUser), ProfileID: uuid.MustParse(awgHTTPProfile),
			BindingID: uuid.MustParse(awgHTTPBinding), Version: version, Digest: hex.EncodeToString(sum[:])}
		raw, err := json.Marshal(want)
		if err != nil || !bytes.Equal(bytes.TrimSpace(w.Body.Bytes()), raw) {
			t.Fatal("receipt differs from exact protocol")
		}
	}
	actualBindingDigest, err := a.BindingDigestForBinding(awgHTTPBinding)
	if err != nil {
		t.Fatal("read synthetic binding digest")
	}
	beforeMismatch := read("awg3")
	wrongDigestBody := bytes.Replace(body, []byte(actualBindingDigest), []byte(strings.Repeat("b", 64)), 1)
	expect(call(mux, http.MethodPost, awgDevicesReconcilePath, wrongDigestBody, cert, cert), http.StatusConflict)
	if !bytes.Equal(beforeMismatch, read("awg3")) {
		t.Fatal("digest mismatch changed the binding")
	}
	checkReceipt(body, 2)
	after := read("awg3")
	if bytes.Equal(after, startTarget) || !bytes.Contains(after, []byte(awgHTTPTestKey(4))) || !bytes.Equal(startDefault, read("awg0")) {
		t.Fatal("update did not reach only the non-default binding")
	}
	checkReceipt(body, 2)
	checkReceipt(bytes.TrimSpace(body), 2)
	for _, version := range []int64{1, 2} {
		conflict := awgHTTPTestBodyForAdapter(t, a, awgHTTPProfile, awgHTTPBinding, version, []map[string]string{})
		expect(call(mux, http.MethodPost, awgDevicesReconcilePath, conflict, cert, cert), http.StatusConflict)
	}
	if !bytes.Equal(after, read("awg3")) {
		t.Fatal("replay or conflict changed the acknowledged binding")
	}
	checkReceipt(awgHTTPTestBodyForAdapter(t, a, awgHTTPProfile, awgHTTPBinding, 3, []map[string]string{}), 3)
	if bytes.Contains(read("awg3"), []byte(awgHTTPTestKey(4))) || !bytes.Equal(startDefault, read("awg0")) {
		t.Fatal("withdrawal changed the wrong binding or retained the peer")
	}
}

func awgHTTPTestAdapter(t *testing.T) (*amneziawg.Adapter, string) {
	t.Helper()
	dir := t.TempDir()
	a := amneziawg.New(amneziawg.Config{Inbound: amneziawg.InboundConfig{Interface: "awg0"}, MultiDevice: true,
		ConfigPath: filepath.Join(dir, "awg0.conf")}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	configureAWGHTTPTestBindings(t, a)
	return a, dir
}

func configureAWGHTTPTestBindings(t *testing.T, a *amneziawg.Adapter) {
	t.Helper()
	path := filepath.Join("..", "core", "amneziawg", "testdata", "geometry3-minted.json")
	fixture, err := os.ReadFile(path)
	var geometry []json.RawMessage
	if err != nil || json.Unmarshal(fixture, &geometry) != nil || len(geometry) == 0 {
		t.Fatal("read synthetic AWG3 geometry")
	}
	apply := func(id, subnet string, port int, v3 bool) {
		t.Helper()
		inbound := map[string]any{"inboundId": id, "subnet": subnet, "serverPrivateKey": awgHTTPTestKey(0),
			"obfuscation": map[string]int{"jc": 4, "jmin": 40, "jmax": 70, "s1": 72, "s2": 56, "h1": 100, "h2": 200, "h3": 300, "h4": 400}}
		if v3 {
			inbound["awgProtocol"], inbound["geometry3"] = 3, geometry[0]
		}
		wire, err := json.Marshal(inbound)
		if err != nil || a.ApplyInbound(port, wire) != nil {
			t.Fatal("configure synthetic AWG binding")
		}
	}
	apply(awgHTTPDefault, "10.66.66.0/24", 51820, false)
	apply(awgHTTPBinding, "10.67.67.0/24", 51830, true)
}
