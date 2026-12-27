package server

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/node/internal/nativegre"
	"github.com/icecompany-tech/iceslab/apps/node/internal/payload"
)

func nativeGRETestFence() nativegre.NativeGREFence {
	return nativegre.NativeGREFence{
		Side: nativegre.NativeGREExit, Revision: "1",
		LinkID: uuid.MustParse("00000000-0000-4000-8000-000000000001"), AttemptID: uuid.MustParse("00000000-0000-4000-8000-000000000002"),
		NodeID: uuid.MustParse("00000000-0000-4000-8000-000000000003"), Generation: uuid.MustParse("00000000-0000-4000-8000-000000000004"),
		ValidUntil: time.Date(2026, 12, 27, 10, 0, 0, 0, time.UTC), PlanSHA256: strings.Repeat("a", 64),
	}
}

func TestNativeGREHTTPDecode(t *testing.T) {
	fence := nativeGRETestFence()
	body, err := json.Marshal(fence)
	if err != nil {
		t.Fatal(err)
	}
	source := string(body)
	if got, err := decodeNativeGREBody[nativegre.NativeGREFence](bytes.NewReader(body)); err != nil || got != fence {
		t.Fatalf("valid fence rejected: %v", err)
	}
	end := nativegre.NativeGREEnd{
		NativeGREPairSide: nativegre.NativeGREPairSide{NodeID: fence.NodeID, Outer: netip.MustParseAddr("192.0.2.2")},
		Generation:        fence.Generation, Inner: netip.MustParsePrefix("10.80.0.0/31"),
	}
	peer := nativegre.NativeGREEnd{
		NativeGREPairSide: nativegre.NativeGREPairSide{NodeID: fence.LinkID, Outer: netip.MustParseAddr("192.0.2.3")},
		Generation:        fence.AttemptID, Inner: netip.MustParsePrefix("10.80.0.1/31"),
	}
	plan := nativegre.NativeGREPlan{
		PairID: fence.LinkID, LinkID: fence.LinkID, AttemptID: fence.AttemptID, Revision: fence.Revision, Entry: peer, Exit: end,
		MTU: 1400, Key: 9, IssuedAt: fence.ValidUntil.Add(-time.Second), ValidUntil: fence.ValidUntil,
		Policies: []nativegre.NativeGREPolicy{{
			Source: netip.MustParsePrefix("10.81.0.0/24"), SNAT: netip.MustParseAddr("198.51.100.5"),
			EntryTable: 260, ExitTable: 261, EntryPriority: 1600, ExitPriority: 1601,
		}},
	}
	prepare, err := json.Marshal(nativegre.NativeGREPrepareRequest{Fence: fence, Plan: plan})
	if err != nil {
		t.Fatal(err)
	}
	if got, err := decodeNativeGREBody[nativegre.NativeGREPrepareRequest](bytes.NewReader(prepare)); err != nil ||
		got.Plan.Exit != end || len(got.Plan.Policies) != 1 || got.Plan.Policies[0] != plan.Policies[0] {
		t.Fatalf("embedded endpoint or policy rejected: %v", err)
	}
	for name, input := range map[string]string{
		"null":       "null",
		"duplicate":  strings.Replace(source, `"side":"exit"`, `"side":"exit","side":"entry"`, 1),
		"case-alias": strings.Replace(source, `"nodeId"`, `"NodeID"`, 1),
		"trailing":   source + "{}",
		"missing":    strings.Replace(source, `"revision":"1",`, "", 1),
		"unknown":    strings.Replace(source, `"side":"exit"`, `"side":"exit","extra":1`, 1),
		"null-field": strings.Replace(source, `"revision":"1"`, `"revision":null`, 1),
		"wrong-type": strings.Replace(source, `"revision":"1"`, `"revision":1`, 1),
		"uuid":       strings.Replace(source, fence.NodeID.String(), strings.ReplaceAll(fence.NodeID.String(), "-", ""), 1),
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := decodeNativeGREBody[nativegre.NativeGREFence](strings.NewReader(input)); err == nil {
				t.Fatal("invalid command accepted")
			}
		})
	}
	ack := nativegre.NativeGREACK{
		NodeID: fence.NodeID, Generation: fence.Generation, Revision: fence.Revision,
		PlanSHA256: fence.PlanSHA256, ObservedAt: fence.ValidUntil, Egress: []nativegre.NativeGREEgressACK{},
	}
	commit, err := json.Marshal(nativegre.NativeGRECommitRequest{Fence: fence, EntryProbe: ack, ExitProbe: ack})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := decodeNativeGREBody[nativegre.NativeGRECommitRequest](bytes.NewReader(commit)); err != nil {
		t.Fatalf("omitted optional field rejected: %v", err)
	}
	badNested := strings.Replace(string(commit), `"egress":[]`, `"egress":[],"egress":[]`, 1)
	if _, err := decodeNativeGREBody[nativegre.NativeGRECommitRequest](strings.NewReader(badNested)); err == nil {
		t.Fatal("duplicate nested field accepted")
	}
	nullOptional := strings.TrimSuffix(string(commit), "}") + `,"exitCommitted":null}`
	if _, err := decodeNativeGREBody[nativegre.NativeGRECommitRequest](strings.NewReader(nullOptional)); err == nil {
		t.Fatal("null optional field accepted")
	}
}

type nativeGREHTTPJournal struct {
	record nativegre.Record
	writes int
}

func (j *nativeGREHTTPJournal) Lock(context.Context, nativegre.Slot) (func(), error) {
	return func() {}, nil
}

func (j *nativeGREHTTPJournal) Load(context.Context, nativegre.Slot) (nativegre.Record, error) {
	return j.record, nil
}

func (j *nativeGREHTTPJournal) Store(_ context.Context, _ nativegre.Slot, value nativegre.Record) error {
	j.record = value
	j.writes++
	return nil
}

// The HTTP revoke fixture starts with no native effects. Calls to any network
// or probe method would fail the test through the unconfigured embedded port.
type nativeGREUnusedBackends struct {
	nativegre.NetlinkBackend
	nativegre.FenceBackend
	nativegre.ProbeBackend
}

func TestNativeGREHTTPPinnedRoutesAndExactRevoke(t *testing.T) {
	cert := &x509.Certificate{Raw: []byte("synthetic panel leaf")}
	fingerprint := sha256.Sum256(cert.Raw)
	badCert := &x509.Certificate{Raw: []byte("synthetic other leaf")}
	request := func(routes http.Handler, method, path, body string, leaf, verified *x509.Certificate) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		if leaf != nil {
			r.TLS = &tls.ConnectionState{HandshakeComplete: true, PeerCertificates: []*x509.Certificate{leaf}}
			if verified != nil {
				r.TLS.VerifiedChains = [][]*x509.Certificate{{verified}}
			}
		}
		w := httptest.NewRecorder()
		routes.ServeHTTP(w, r)
		return w
	}
	srv := &Server{cfg: Config{Payload: &payload.Payload{PanelClientFingerprint: hex.EncodeToString(fingerprint[:])}},
		greControl: http.NotFoundHandler()}
	handler := srv.routes()
	for _, path := range []string{nativegre.NativeGREPreparePath, nativegre.NativeGREProbePath, nativegre.NativeGRECommitPath, nativegre.NativeGRERevokePath} {
		if got := request(handler, http.MethodPost, path, "{}", nil, nil); got.Code != http.StatusForbidden {
			t.Fatalf("anonymous %s: %d", path, got.Code)
		}
		if got := request(handler, http.MethodPost, path, "{}", badCert, badCert); got.Code != http.StatusForbidden {
			t.Fatalf("foreign CA-verified leaf %s: %d", path, got.Code)
		}
		if got := request(handler, http.MethodPost, path, "{}", cert, nil); got.Code != http.StatusForbidden {
			t.Fatalf("unverified pinned leaf %s: %d", path, got.Code)
		}
		if got := request(handler, http.MethodPost, path, "{}", cert, cert); got.Code != http.StatusServiceUnavailable {
			t.Fatalf("executor disabled %s: %d", path, got.Code)
		}
	}
	path := nativegre.NativeGRERevokePath
	srv.cfg.NativeGRE = &nativegre.Control{}
	if got := request(handler, http.MethodPost, path, "{}", cert, cert); got.Code != http.StatusServiceUnavailable {
		t.Fatalf("unconfigured control accepted: %d", got.Code)
	}
	if got := request(handler, http.MethodGet, path, "", cert, cert); got.Code != http.StatusMethodNotAllowed || got.Header().Get("Allow") != "POST" {
		t.Fatalf("unexpected GET result: %d", got.Code)
	}
	if got := request(handler, http.MethodPost, path+"?x=1", "", cert, cert); got.Code != http.StatusBadRequest {
		t.Fatalf("unexpected query response: %d", got.Code)
	}
	fence := nativeGRETestFence()
	journal := &nativeGREHTTPJournal{}
	backend := nativeGREUnusedBackends{}
	executor, err := nativegre.NewExecutor(nativegre.Endpoint{
		Namespace: 101, NodeID: fence.NodeID, Generation: fence.Generation,
	}, backend, backend, journal)
	if err != nil {
		t.Fatal(err)
	}
	srv.cfg.NativeGRE, err = nativegre.NewControl(executor, func(context.Context, nativegre.NativeGREFence) (nativegre.Admission, error) {
		t.Fatal("a revoke must not call admission inspection")
		return nativegre.Admission{}, nil
	}, backend)
	if err != nil {
		t.Fatal(err)
	}
	if got := request(handler, http.MethodPost, path, strings.Repeat("x", maxNativeGRERequestBytes+1), cert, cert); got.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("body limit response: %d", got.Code)
	}
	if got := request(handler, http.MethodPost, path, `{"unknown":1}`, cert, cert); got.Code != http.StatusBadRequest || journal.writes != 0 {
		t.Fatalf("malformed revoke changed state: %d, writes %d", got.Code, journal.writes)
	}
	body, err := json.Marshal(fence)
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		got := request(handler, http.MethodPost, path, string(body), cert, cert)
		if got.Code != http.StatusOK || strings.TrimSpace(got.Body.String()) != string(body) ||
			journal.writes != 1 || journal.record.Phase != nativegre.Closed {
			t.Fatalf("unexpected revoke response or journal: %d, writes %d", got.Code, journal.writes)
		}
	}
}
