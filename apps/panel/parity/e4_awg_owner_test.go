package parity_test

import (
	"bytes"
	"context"
	"crypto/ecdh"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	panelapp "github.com/icecompany-tech/iceslab/apps/panel/internal/app"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/awgdevices"
)

type ownerSimulator struct {
	f        productAccessOperator
	agent    *observedAWGAgent
	endpoint panelapp.AWGOwnerEndpoint
	pki      greR2PKI
	localPSK string
	ownerID  uuid.UUID
	telegram int64
	version  int64
}

const syntheticTelegram int64 = 724533

const ownerCore3 = `{"cores":[{"name":"amneziawg","engine":"amneziawg","installed":true,"version":"3.1.20260906","toolsVersion":"3.1.20260812","awgProtocol":3,"awgGenerations":[1,3]}]}`

func newOwnerSimulator(t *testing.T, f productAccessOperator, agent *observedAWGAgent, target awgdevices.Target, profile, ownerID uuid.UUID, telegram int64) ownerSimulator {
	// This trust root is independent of the panel to node trust root.
	pki := greR2NewPKI(t)
	s := ownerSimulator{f: f, agent: agent, endpoint: panelapp.AWGOwnerEndpoint{
		ClientSHA256: sha256.Sum256(pki.panel.cert.Raw), Target: target, ProfileID: profile, Host: netip.MustParseAddr("127.0.0.1"),
	}, pki: pki, ownerID: ownerID, telegram: telegram}
	s.version = s.ownerVersion(t, ownerID, telegram)
	return s
}

// Sign positive fixtures inside the 60-second validity window. A guest
// clock correction between the HTTP request and ACK can otherwise make a
// just-created assertion appear to come from the future. The real handlers
// reject both future and expired assertions, including on replay.
func ownerFixtureTime() int64 { return time.Now().Unix() - 10 }

func ownerRequest(v awgdevices.Device, ownerVersion int64) map[string]any {
	body := map[string]any{"operationId": uuid.NewString(), "issuedAt": ownerFixtureTime(), "telegramId": syntheticTelegram, "ownerId": v.OwnerID.String(), "deviceId": v.DeviceID.String(), "publicKey": v.PublicKey, "ownerVersion": ownerVersion}
	if v.PSKSHA256 != "" {
		body["pskSha256"] = v.PSKSHA256
	}
	return body
}

func (s ownerSimulator) request(v awgdevices.Device) map[string]any {
	body := ownerRequest(v, s.version)
	body["telegramId"] = s.telegram
	return body
}

func (s ownerSimulator) ownerVersion(t *testing.T, ownerID uuid.UUID, telegram int64) int64 {
	t.Helper()
	roots := x509.NewCertPool()
	roots.AddCert(s.pki.ca.cert)
	cert := func(c greR2Certificate) tls.Certificate {
		return tls.Certificate{Certificate: [][]byte{c.cert.Raw}, PrivateKey: c.key}
	}
	srv := httptest.NewUnstartedServer(s.endpoint.Handler(awgdevices.NewStore(s.f.pool), s.agent))
	srv.TLS = &tls.Config{MinVersion: tls.VersionTLS13, Certificates: []tls.Certificate{cert(s.pki.agent)}, ClientAuth: tls.RequireAndVerifyClientCert, ClientCAs: roots}
	srv.StartTLS()
	defer srv.Close()
	client := &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{MinVersion: tls.VersionTLS13, RootCAs: roots, Certificates: []tls.Certificate{cert(s.pki.panel)}}}, Timeout: 10 * time.Second}
	defer client.CloseIdleConnections()
	raw, err := json.Marshal(map[string]any{"ownerId": ownerID.String(), "telegramId": telegram})
	if err != nil {
		t.Fatal("marshal owner version request")
	}
	req, err := http.NewRequestWithContext(s.f.ctx, http.MethodPost, srv.URL+"/v1/awg/owner-version", bytes.NewReader(raw))
	if err != nil {
		t.Fatal("create owner version request")
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal("owner version mTLS request failed")
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 4096))
	if err != nil || resp.StatusCode != http.StatusOK || resp.Header.Get("Cache-Control") != "no-store" {
		t.Fatalf("owner version status=%d", resp.StatusCode)
	}
	var fields map[string]json.RawMessage
	var version int64
	if json.Unmarshal(data, &fields) != nil || len(fields) != 1 || json.Unmarshal(fields["ownerVersion"], &version) != nil || version <= 0 {
		t.Fatal("invalid owner version response")
	}
	return version
}

// Start a new listener, handler and store on each call to test replay across
// restarts, including operations for which no successful response was sent.
func (s ownerSimulator) call(t *testing.T, body map[string]any, caller greR2Certificate, status int, calls int) []byte {
	t.Helper()
	return s.post(t, "issue", body, caller, status, calls)
}
func (s ownerSimulator) post(t *testing.T, action string, body map[string]any, caller greR2Certificate, status, calls int) []byte {
	t.Helper()
	before := s.agent.calls
	acks, emptyAcks := s.agent.acks, s.agent.emptyAcks
	roots := x509.NewCertPool()
	roots.AddCert(s.pki.ca.cert)
	cert := func(c greR2Certificate) tls.Certificate {
		return tls.Certificate{Certificate: [][]byte{c.cert.Raw}, PrivateKey: c.key}
	}
	srv := httptest.NewUnstartedServer(s.endpoint.Handler(awgdevices.NewStore(s.f.pool), s.agent))
	srv.TLS = &tls.Config{MinVersion: tls.VersionTLS13, Certificates: []tls.Certificate{cert(s.pki.agent)}, ClientAuth: tls.RequireAndVerifyClientCert, ClientCAs: roots}
	srv.StartTLS()
	defer srv.Close()
	client := &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{MinVersion: tls.VersionTLS13, RootCAs: roots, Certificates: []tls.Certificate{cert(caller)}}}, Timeout: 10 * time.Second}
	defer client.CloseIdleConnections()
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatal("marshal owner request")
	}
	req, err := http.NewRequestWithContext(s.f.ctx, http.MethodPost, srv.URL+"/v1/awg/"+action, bytes.NewReader(raw))
	if err != nil {
		t.Fatal("create owner request")
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal("owner mTLS request failed")
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	srv.Close()
	if err != nil || resp.Header.Get("Cache-Control") != "no-store" || resp.StatusCode != status || s.agent.calls != before+calls || status != 200 && len(data) > 0 {
		issuedAt, _ := body["issuedAt"].(int64)
		t.Fatalf("owner %s status=%d expected=%d calls=%d expected=%d bytes=%d acks=%d empty=%d age=%d", action, resp.StatusCode, status, s.agent.calls-before, calls, len(data), s.agent.acks-acks, s.agent.emptyAcks-emptyAcks, time.Now().Unix()-issuedAt)
	}
	return data
}

func (s ownerSimulator) controls(t *testing.T, v awgdevices.Device, other uuid.UUID) {
	t.Helper()
	s.call(t, s.request(v), greR2IssueCertificate(t, &s.pki.ca, x509.ExtKeyUsageClientAuth), 403, 0)
	for key, value := range map[string]any{"deviceId": uuid.NewString(), "ownerId": other.String(), "publicKey": base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{8}, 32)), "issuedAt": time.Now().Unix() - 120, "telegramId": syntheticTelegram + 1} {
		body := s.request(v)
		body[key] = value
		s.call(t, body, s.pki.panel, 409, 0)
	}
	future := s.request(v)
	future["issuedAt"] = time.Now().Unix() + 120
	s.call(t, future, s.pki.panel, 409, 0)
	extra := s.request(v)
	extra["profileId"] = uuid.NewString()
	s.call(t, extra, s.pki.panel, 400, 0)
	s.cancelOnReceipt(t, v)
	if s.endpoint.Generation3 {
		return
	}
	// A valid but oversized set of decoys cannot be exported as a QR.
	s.f.exec("UPDATE profiles SET config=jsonb_set(config,'{obfuscation}', (config->'obfuscation') || jsonb_build_object('i1',repeat('a',512),'i2',repeat('b',512),'i3','c')) WHERE id=$1", v.ProfileID)
	s.call(t, s.request(v), s.pki.panel, 409, 0)
	s.f.exec("UPDATE profiles SET config=config #- '{obfuscation,i1}' #- '{obfuscation,i2}' #- '{obfuscation,i3}' WHERE id=$1", v.ProfileID)
}

func (s ownerSimulator) issue(t *testing.T, v awgdevices.Device, port int) []byte {
	t.Helper()
	req := s.request(v)
	data := s.call(t, req, s.pki.panel, 200, 1)
	var fields map[string]json.RawMessage
	want := 11
	if v.PSKSHA256 != "" {
		want++
	}
	if s.endpoint.Generation3 {
		want++
	}
	if json.Unmarshal(data, &fields) != nil || len(fields) != want || (fields["geometry3"] != nil) != s.endpoint.Generation3 || (s.endpoint.Generation3 && string(fields["obfuscation"]) != "{}") {
		t.Fatal("unexpected owner response shape")
	}
	for key, value := range map[string]string{"deviceId": v.DeviceID.String(), "publicKey": v.PublicKey, "operationId": req["operationId"].(string), "ip": v.PeerIP.String(), "host": s.endpoint.Host.String(), "bindingId": s.endpoint.Target.BindingID.String()} {
		var actual string
		if json.Unmarshal(fields[key], &actual) != nil || actual != value {
			t.Fatal("owner response mismatched", key)
		}
	}
	if s.agent.last.Version <= 0 || string(fields["deliveryRevision"]) != strconv.FormatInt(s.agent.last.Version, 10) || string(fields["revision"]) != "1" || string(fields["port"]) != strconv.Itoa(port) || fields["serverPublicKey"] == nil || fields["obfuscation"] == nil {
		t.Fatal("missing AWG parameters")
	}
	s.call(t, req, s.pki.panel, 409, 0)
	return data
}

func (s ownerSimulator) revoke(t *testing.T, v awgdevices.Device) {
	t.Helper()
	s.revokeOnly(t, v)
	s.call(t, s.request(v), s.pki.panel, 409, 0)
}

// The same operation must still succeed with a valid timestamp. An
// invalid assertion may neither apply a device change nor consume its ID.
func (s ownerSimulator) rejectOutsideWindow(t *testing.T, action string, body map[string]any) {
	t.Helper()
	original := body["issuedAt"]
	for _, offset := range []int64{-120, 120} {
		body["issuedAt"] = time.Now().Unix() + offset
		s.post(t, action, body, s.pki.panel, 409, 0)
	}
	body["issuedAt"] = original
}

func (s ownerSimulator) revokeOnly(t *testing.T, v awgdevices.Device) {
	t.Helper()
	body := s.request(v)
	body["expectedRevision"] = v.Revision
	s.rejectOutsideWindow(t, "revoke", body)
	for key, value := range map[string]any{"telegramId": syntheticTelegram + 1, "expectedRevision": v.Revision + 1, "publicKey": base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{8}, 32))} {
		old := body[key]
		body[key] = value
		s.post(t, "revoke", body, s.pki.panel, 409, 0)
		body[key] = old
	}
	s.post(t, "revoke", body, s.pki.panel, 202, 0)
	s.post(t, "revoke", body, s.pki.panel, 409, 0)
}

// Cancel on the PostgreSQL receipt COMMIT response. No sleeps or production
// hooks are needed to hit the post-commit delivery boundary.
type cancelReceipt struct {
	commits int
	cancel  context.CancelFunc
}

func (*cancelReceipt) TraceQueryStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryStartData) context.Context {
	return ctx
}

func (c *cancelReceipt) TraceQueryEnd(_ context.Context, _ *pgx.Conn, data pgx.TraceQueryEndData) {
	if data.Err == nil && strings.EqualFold(data.CommandTag.String(), "COMMIT") {
		c.commits++
		if c.commits == 2 {
			c.cancel()
		}
	}
}

func (s ownerSimulator) cancelOnReceipt(t *testing.T, v awgdevices.Device) {
	t.Helper()
	ctx, cancel := context.WithCancel(s.f.ctx)
	defer cancel()
	trace := &cancelReceipt{cancel: cancel}
	config := s.f.pool.Config()
	config.ConnConfig.Tracer = trace
	pool, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		t.Fatal("test owner pool")
	}
	defer pool.Close()
	before := s.agent.calls
	o := awgdevices.OwnerIssue{Generation3: s.endpoint.Generation3, Identity: v.Identity, PublicKey: v.PublicKey, TelegramID: s.telegram, OwnerVersion: s.version, OperationID: uuid.New(), IssuedAt: ownerFixtureTime()}
	params, err := awgdevices.NewStore(pool).IssueForOwner(ctx, s.agent, s.endpoint.Target, o)
	if err == nil || params.DeviceID != uuid.Nil || trace.commits != 2 || ctx.Err() == nil || s.agent.calls != before+2 || len(s.agent.last.Devices) != 0 {
		t.Fatal("cancelled receipt was not fenced")
	}
}

// A telegram relink during the ACK transaction permanently fences the device,
// even after the account is changed back. The fresh owner version is obtained
// explicitly; no guessed version or retry is accepted by this stand.
func (s *ownerSimulator) relinkDuringACK(t *testing.T, v awgdevices.Device) {
	t.Helper()
	oldVersion := s.version
	old := s.request(v)
	s.agent.after = func() error {
		if _, err := s.f.pool.Exec(s.f.ctx, "UPDATE users SET telegram_id=$1 WHERE id=$2", s.telegram+1, v.OwnerID); err != nil {
			return err
		}
		_, err := s.f.pool.Exec(s.f.ctx, "UPDATE users SET telegram_id=$1 WHERE id=$2", s.telegram, v.OwnerID)
		return err
	}
	s.call(t, old, s.pki.panel, 409, 2)
	if len(s.agent.last.Devices) != 0 {
		t.Fatal("telegram relink left the old device applied")
	}
	fresh := s.ownerVersion(t, v.OwnerID, s.telegram)
	if fresh <= s.version {
		t.Fatal("owner version did not advance after telegram relink")
	}
	s.version = fresh
	s.call(t, old, s.pki.panel, 409, 0)
	newOperation := s.request(v)
	if newOperation["operationId"] == old["operationId"] || newOperation["ownerVersion"] != fresh {
		t.Fatal("fresh relink request did not carry a new operation and owner version")
	}
	s.call(t, newOperation, s.pki.panel, 409, 0)
	key, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal("generate stale relink device")
	}
	unused := awgdevices.Device{Revision: 1, Reservation: awgdevices.Reservation{Identity: awgdevices.Identity{DeviceID: uuid.New(), OwnerID: v.OwnerID, ProfileID: v.ProfileID}, PublicKey: base64.StdEncoding.EncodeToString(key.PublicKey().Bytes()), PeerIP: netip.MustParseAddr("10.66.66.8")}}
	stale := ownerRequest(unused, oldVersion)
	stale["telegramId"] = s.telegram
	s.post(t, "reserve", stale, s.pki.panel, 409, 0)
}

func (s ownerSimulator) reserve(t *testing.T, user uuid.UUID, expected string) (awgdevices.Device, string) {
	key, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal("generate client key")
	}
	v := awgdevices.Device{Revision: 1, Reservation: awgdevices.Reservation{Identity: awgdevices.Identity{DeviceID: uuid.New(), OwnerID: user, ProfileID: s.endpoint.ProfileID}, PublicKey: base64.StdEncoding.EncodeToString(key.PublicKey().Bytes()), PeerIP: netip.MustParseAddr(expected)}}
	if s.localPSK != "" {
		raw, err := base64.StdEncoding.Strict().DecodeString(s.localPSK)
		if err != nil || len(raw) != 32 {
			t.Fatal("invalid synthetic external key")
		}
		v.PSKSHA256 = fmt.Sprintf("%x", sha256.Sum256(raw))
	}
	req := s.request(v)
	req["ip"] = expected
	s.post(t, "reserve", req, s.pki.panel, 400, 0)
	delete(req, "ip")
	s.rejectOutsideWindow(t, "reserve", req)
	req["telegramId"] = syntheticTelegram + 1
	s.post(t, "reserve", req, s.pki.panel, 409, 0)
	req["telegramId"] = syntheticTelegram
	s.call(t, s.request(v), s.pki.panel, 409, 0)
	check := func(body []byte) {
		if strings.TrimSpace(string(body)) != "{\"revision\":1}" {
			t.Fatal("reservation leaked material or changed revision")
		}
	}
	check(s.post(t, "reserve", req, s.pki.panel, 200, 0))
	s.post(t, "reserve", req, s.pki.panel, 409, 0)
	s.call(t, req, s.pki.panel, 409, 0)
	check(s.post(t, "reserve", s.request(v), s.pki.panel, 200, 0))
	return v, base64.StdEncoding.EncodeToString(key.Bytes())
}

func (s ownerSimulator) geometryControls(t *testing.T, v awgdevices.Device, geometry []byte) {
	t.Helper()
	node := s.endpoint.Target.NodeID
	s.f.exec("UPDATE nodes SET cores=NULL WHERE id=$1", node)
	s.call(t, s.request(v), s.pki.panel, 409, 0)
	s.f.exec("UPDATE nodes SET cores=jsonb_set($1::jsonb,'{cores,0,awgProtocol}','1') WHERE id=$2", ownerCore3, node)
	s.call(t, s.request(v), s.pki.panel, 409, 0)
	for _, field := range []string{"awgProtocol", "installed", "awgGenerations"} {
		s.f.exec("UPDATE nodes SET cores=$1::jsonb #- ARRAY['cores','0',$2::text] WHERE id=$3", ownerCore3, field, node)
		s.call(t, s.request(v), s.pki.panel, 409, 0)
	}
	s.f.exec("UPDATE nodes SET cores=$1::jsonb WHERE id=$2", ownerCore3, node)
	reset := func() { s.f.exec("UPDATE nodes SET awg3_geometry=$1::jsonb WHERE id=$2", string(geometry), node) }
	s.f.exec("UPDATE profiles SET awg_protocol=1 WHERE id=$1", v.ProfileID)
	s.call(t, s.request(v), s.pki.panel, 409, 0)
	s.f.exec("UPDATE profiles SET awg_protocol=3 WHERE id=$1", v.ProfileID)
	for _, update := range []string{
		"NULL",
		"awg3_geometry - 'headerProtectionKey'",
		"awg3_geometry - 'i1'",
		"awg3_geometry || jsonb_build_object('i5','!')",
		"awg3_geometry || jsonb_build_object('i1',repeat('a',512),'i2',repeat('b',512))",
		"awg3_geometry || jsonb_build_object('extra','unexpected')",
	} {
		s.f.exec("UPDATE nodes SET awg3_geometry="+update+" WHERE id=$1", node)
		s.call(t, s.request(v), s.pki.panel, 409, 0)
		reset()
	}
	// Valid settings on each end, but a different MTU cannot share a receipt.
	const drift = "UPDATE nodes SET awg3_geometry=jsonb_set(awg3_geometry,'{mtu}','1375') WHERE id=$1"
	s.f.exec(drift, node)
	s.call(t, s.request(v), s.pki.panel, 409, 2)
	reset()
	s.agent.after = func() error { _, err := s.f.pool.Exec(s.f.ctx, drift, node); return err }
	s.call(t, s.request(v), s.pki.panel, 409, 2)
	if len(s.agent.last.Devices) != 0 {
		t.Fatal("stale generation 3 grant survived the geometry change")
	}
	reset()
}
