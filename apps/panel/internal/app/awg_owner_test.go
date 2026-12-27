package app

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/awgdevices"
	wire "github.com/icecompany-tech/iceslab/packages/contract"
)

type awgOwnerTestAgent struct{}

func (awgOwnerTestAgent) ReconcileAWGDevices(context.Context, uuid.UUID, wire.AWGDeviceSnapshot) error {
	return nil
}

func ownerTestCertificate(raw string, notBefore, notAfter time.Time) *x509.Certificate {
	return &x509.Certificate{Raw: []byte(raw), NotBefore: notBefore, NotAfter: notAfter}
}

func ownerTestRequest(body []byte, state *tls.ConnectionState) *http.Request {
	r := httptest.NewRequest(http.MethodPost, "/v1/awg/issue", bytes.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	r.TLS = state
	return r
}

func TestAWGOwnerHandlerDefaultDeniesUntrustedTLS(t *testing.T) {
	now := time.Now().UTC()
	good := ownerTestCertificate("owner-good", now.Add(-time.Minute), now.Add(time.Minute))
	foreign := ownerTestCertificate("owner-foreign", now.Add(-time.Minute), now.Add(time.Minute))
	expired := ownerTestCertificate("owner-expired", now.Add(-2*time.Minute), now.Add(-time.Minute))
	pin := sha256.Sum256(good.Raw)
	endpoint := AWGOwnerEndpoint{ClientSHA256: pin, Target: awgdevices.Target{NodeID: uuid.New(), BindingID: uuid.New()}, ProfileID: uuid.New(), Host: netip.MustParseAddr("127.0.0.1")}
	h := endpoint.Handler(new(awgdevices.Store), awgOwnerTestAgent{})
	validState := func(cert *x509.Certificate) *tls.ConnectionState {
		return &tls.ConnectionState{HandshakeComplete: true, PeerCertificates: []*x509.Certificate{cert}, VerifiedChains: [][]*x509.Certificate{{cert}}}
	}
	for name, state := range map[string]*tls.ConnectionState{
		"without TLS":             nil,
		"without verified chains": {HandshakeComplete: true, PeerCertificates: []*x509.Certificate{good}},
		"foreign pin":             validState(foreign),
		"expired certificate":     validState(expired),
	} {
		t.Run(name, func(t *testing.T) {
			r := ownerTestRequest([]byte(`{}`), state)
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)
			if w.Code != http.StatusForbidden {
				t.Fatalf("untrusted owner request: HTTP %d, want 403", w.Code)
			}
		})
	}
	t.Run("without endpoint pin", func(t *testing.T) {
		r := ownerTestRequest([]byte(`{}`), validState(good))
		w := httptest.NewRecorder()
		AWGOwnerEndpoint{Target: endpoint.Target, ProfileID: endpoint.ProfileID, Host: endpoint.Host}.Handler(new(awgdevices.Store), awgOwnerTestAgent{}).ServeHTTP(w, r)
		if w.Code != http.StatusForbidden {
			t.Fatalf("unpinned owner request: HTTP %d, want 403", w.Code)
		}
	})
}

func TestParseOwnerIssueStrictVersioned(t *testing.T) {
	profile, operation, device, owner := uuid.New(), uuid.New(), uuid.New(), uuid.New()
	keyBytes := make([]byte, 32)
	keyBytes[0] = 1
	key := base64.StdEncoding.EncodeToString(keyBytes)
	base := map[string]any{
		"operationId": operation.String(), "deviceId": device.String(), "ownerId": owner.String(),
		"issuedAt": time.Now().Unix(), "telegramId": int64(700000001), "ownerVersion": int64(9), "publicKey": key,
	}
	marshal := func(v map[string]any) []byte {
		t.Helper()
		raw, err := json.Marshal(v)
		if err != nil {
			t.Fatal("marshal synthetic owner issue")
		}
		return raw
	}
	if got, ok := parseOwnerIssue(marshal(base), profile); !ok || got.ProfileID != profile || got.OperationID != operation || got.DeviceID != device || got.OwnerID != owner || got.TelegramID != 700000001 || got.OwnerVersion != 9 || got.PublicKey != key {
		t.Fatal("valid versioned owner issue rejected")
	}
	psk := cloneOwnerIssue(base)
	psk["pskSha256"] = strings.Repeat("a", 64)
	if got, ok := parseOwnerIssue(marshal(psk), profile); !ok || got.OwnerVersion != 9 || got.PSKSHA256 != psk["pskSha256"] {
		t.Fatal("versioned issue with PSK rejected")
	}
	psk["expectedRevision"] = int64(7)
	if got, revision, ok := parseOwnerRevocation(marshal(psk), profile); !ok || revision != 7 || got.OwnerVersion != 9 || got.PSKSHA256 != psk["pskSha256"] {
		t.Fatal("versioned revoke with PSK rejected")
	}
	delete(psk, "pskSha256")
	if got, revision, ok := parseOwnerRevocation(marshal(psk), profile); !ok || revision != 7 || got.OwnerVersion != 9 || got.PSKSHA256 != "" {
		t.Fatal("versioned revoke without PSK rejected")
	}
	psk["expectedRevision"] = int64(0)
	if _, _, ok := parseOwnerRevocation(marshal(psk), profile); ok {
		t.Fatal("revoke accepted a nonpositive revision")
	}
	cases := map[string][]byte{}
	missingVersion := cloneOwnerIssue(base)
	delete(missingVersion, "ownerVersion")
	cases["legacy unversioned assertion"] = marshal(missingVersion)
	missingVersion["expectedRevision"] = 7
	if _, _, ok := parseOwnerRevocation(marshal(missingVersion), profile); ok {
		t.Fatal("legacy unversioned revoke accepted")
	}
	for name, version := range map[string]any{"zero": 0, "negative": -1, "quoted": "9", "null": nil, "fraction": 1.5} {
		bad := cloneOwnerIssue(base)
		bad["ownerVersion"] = version
		cases["version "+name] = marshal(bad)
	}
	aliasedVersion := cloneOwnerIssue(base)
	delete(aliasedVersion, "ownerVersion")
	aliasedVersion["OwnerVersion"] = 9
	cases["case alias version"] = marshal(aliasedVersion)
	badPSK := cloneOwnerIssue(base)
	badPSK["pskSha256"] = strings.Repeat("z", 64)
	cases["invalid PSK digest"] = marshal(badPSK)
	badUUID := cloneOwnerIssue(base)
	badUUID["deviceId"] = "not-a-uuid"
	cases["bad UUID"] = marshal(badUUID)
	cases["duplicate key"] = []byte(`{"operationId":"` + operation.String() + `","deviceId":"` + device.String() + `","ownerId":"` + owner.String() + `","issuedAt":1,"telegramId":700000001,"ownerVersion":9,"publicKey":"` + key + `","ownerId":"` + owner.String() + `"}`)
	nullValue := cloneOwnerIssue(base)
	nullValue["telegramId"] = nil
	cases["raw null"] = marshal(nullValue)
	unknown := cloneOwnerIssue(base)
	unknown["extra"] = true
	cases["unknown field"] = marshal(unknown)
	cases["trailing data"] = append(marshal(base), []byte(`{}`)...)
	for name, raw := range cases {
		t.Run(name, func(t *testing.T) {
			if _, ok := parseOwnerIssue(raw, profile); ok {
				t.Fatal("malformed owner issue accepted")
			}
		})
	}
}

func cloneOwnerIssue(in map[string]any) map[string]any {
	out := make(map[string]any, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}

func TestAWGOwnerVersionPinnedLookup(t *testing.T) {
	now := time.Now()
	cert := ownerTestCertificate("owner-version-good", now.Add(-time.Minute), now.Add(time.Minute))
	foreign := ownerTestCertificate("owner-version-foreign", now.Add(-time.Minute), now.Add(time.Minute))
	tlsState := func(cert *x509.Certificate) *tls.ConnectionState {
		return &tls.ConnectionState{HandshakeComplete: true, PeerCertificates: []*x509.Certificate{cert}, VerifiedChains: [][]*x509.Certificate{{cert}}}
	}
	owner := uuid.MustParse("6be360a2-4979-49cd-bbd6-a1441acc6ca8")
	const prefix = `{"ownerId":"6be360a2-4979-49cd-bbd6-a1441acc6ca8","telegramId":`
	type requestCase struct {
		name, body, header, value, suffix string
		state                             *tls.ConnectionState
		result                            int64
		err                               error
		want                              int
		lookup                            bool
	}
	for _, tc := range []requestCase{
		{name: "version without ingress or agent", body: prefix + "9007199254740993}", state: tlsState(cert), result: 42, want: 200, lookup: true},
		{name: "pair mismatch", body: prefix + "9007199254740993}", state: tlsState(cert), err: errors.New("synthetic backend details"), want: 409, lookup: true},
		{name: "invalid store version", body: prefix + "9007199254740993}", state: tlsState(cert), want: 409, lookup: true},
		{name: "missing TLS", body: prefix + "9007199254740993}", want: 403},
		{name: "foreign pin", body: prefix + "9007199254740993}", state: tlsState(foreign), want: 403},
		{name: "browser Origin", body: prefix + "9007199254740993}", header: "Origin", value: "https://example.invalid", state: tlsState(cert), want: 400},
		{name: "bearer token", body: prefix + "9007199254740993}", header: "Authorization", value: "Bearer synthetic", state: tlsState(cert), want: 400},
		{name: "browser cookie", body: prefix + "9007199254740993}", header: "Cookie", value: "session=synthetic", state: tlsState(cert), want: 400},
		{name: "query", body: prefix + "9007199254740993}", suffix: "?ownerId=ignored", state: tlsState(cert), want: 400},
		{name: "unknown field", body: prefix + `1,"ownerVersion":1}`, state: tlsState(cert), want: 400},
		{name: "duplicate field", body: prefix + `1,"telegram\u0049d":1}`, state: tlsState(cert), want: 400},
		{name: "noncanonical UUID", body: `{"ownerId":"6BE360A2-4979-49CD-BBD6-A1441ACC6CA8","telegramId":1}`, state: tlsState(cert), want: 400},
		{name: "quoted ID", body: prefix + `"1"}`, state: tlsState(cert), want: 400},
		{name: "null ID", body: prefix + "null}", state: tlsState(cert), want: 400},
		{name: "zero ID", body: prefix + "0}", state: tlsState(cert), want: 400},
		{name: "missing Telegram", body: `{"ownerId":"6be360a2-4979-49cd-bbd6-a1441acc6ca8"}`, state: tlsState(cert), want: 400},
		{name: "trailing data", body: prefix + "1}{}", state: tlsState(cert), want: 400},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			lookup := func(_ context.Context, id uuid.UUID, telegramID int64) (int64, error) {
				calls++
				if id != owner || telegramID != 9007199254740993 {
					t.Fatal("unexpected owner pair")
				}
				return tc.result, tc.err
			}
			h := (AWGOwnerEndpoint{ClientSHA256: sha256.Sum256(cert.Raw)}).ownerHandler(nil, nil, lookup)
			r := httptest.NewRequest(http.MethodPost, "/v1/awg/owner-version"+tc.suffix, strings.NewReader(tc.body))
			r.Header.Set("Content-Type", "application/json")
			r.TLS = tc.state
			if tc.header != "" {
				r.Header.Set(tc.header, tc.value)
			}
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)
			if w.Code != tc.want || calls > 1 || (calls == 1) != tc.lookup || w.Header().Get("Cache-Control") != "no-store" {
				t.Fatalf("status=%d lookup calls=%d, want status=%d lookup=%t", w.Code, calls, tc.want, tc.lookup)
			}
			if tc.want == http.StatusOK {
				if strings.TrimSpace(w.Body.String()) != `{"ownerVersion":42}` || w.Header().Get("Content-Type") != "application/json" {
					t.Fatal("version response must contain only the version")
				}
			} else if w.Body.Len() != 0 {
				t.Fatal("error response disclosed a body")
			}
		})
	}
}

func TestAWGOwnerMutationsRejectUnversioned(t *testing.T) {
	now := time.Now()
	cert := ownerTestCertificate("owner-mutation-good", now.Add(-time.Minute), now.Add(time.Minute))
	endpoint := AWGOwnerEndpoint{ClientSHA256: sha256.Sum256(cert.Raw), ProfileID: uuid.New(), Host: netip.MustParseAddr("192.0.2.42")}
	h := endpoint.Handler(new(awgdevices.Store), awgOwnerTestAgent{})
	for _, action := range []string{"reserve", "issue", "revoke"} {
		t.Run(action, func(t *testing.T) {
			fields := map[string]any{
				"operationId": uuid.New().String(), "deviceId": uuid.New().String(), "ownerId": uuid.New().String(),
				"telegramId": int64(700000001), "issuedAt": now.Unix(), "publicKey": strings.Repeat("a", 43) + "=",
			}
			if action == "revoke" {
				fields["expectedRevision"] = 1
			}
			body, err := json.Marshal(fields)
			if err != nil {
				t.Fatal(err)
			}
			r := httptest.NewRequest(http.MethodPost, "/v1/awg/"+action, bytes.NewReader(body))
			r.Header.Set("Content-Type", "application/json")
			r.TLS = &tls.ConnectionState{HandshakeComplete: true, PeerCertificates: []*x509.Certificate{cert}, VerifiedChains: [][]*x509.Certificate{{cert}}}
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)
			if w.Code != http.StatusBadRequest {
				t.Fatalf("unversioned %s: got HTTP %d, want 400", action, w.Code)
			}
		})
	}
}
