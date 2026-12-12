package contract

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"
)

func assetSHA(body []byte) string {
	sum := sha256.Sum256(body)
	return hex.EncodeToString(sum[:])
}

func TestListAssetsMTLSAndValidation(t *testing.T) {
	p := newTransportTestPKI(t)
	nodeID := uuid.New()
	body := `{"files":[{"name":"geosite.dat","sha256":"` + strings.Repeat("a", 64) + `","size":12},{"name":"iceslab-mine.ads.json","sha256":"` + strings.Repeat("b", 64) + `","size":0}]}`
	address := p.serve(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/assets" || r.TLS == nil {
			t.Errorf("unexpected asset request: %s %s tls=%v", r.Method, r.URL.Path, r.TLS != nil)
		}
		if b, err := io.ReadAll(r.Body); err != nil || len(b) != 0 {
			t.Errorf("GET body length: %d, err=%v", len(b), err)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, body)
	})
	tr, db := p.transport(t, address)
	db.id = nodeID
	got, err := tr.ListAssets(t.Context(), nodeID)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].Name != "geosite.dat" || got[1].Size != 0 {
		t.Fatalf("asset list mismatch: %+v", got)
	}
}

func TestListAssetsRejectsInvalidReplies(t *testing.T) {
	cases := []struct {
		name string
		body string
		code int
		want error
	}{
		{name: "trailing", body: `{"files":[]} {}`, code: http.StatusOK, want: ErrAgentUnconfirmed},
		{name: "duplicate", body: `{"files":[{"name":"geosite.dat","sha256":"` + strings.Repeat("a", 64) + `","size":1},{"name":"geosite.dat","sha256":"` + strings.Repeat("b", 64) + `","size":2}]}`, code: http.StatusOK, want: ErrAgentUnconfirmed},
		{name: "bad name", body: `{"files":[{"name":"../geo.dat","sha256":"` + strings.Repeat("a", 64) + `","size":1}]}`, code: http.StatusOK, want: ErrAgentUnconfirmed},
		{name: "bad sha", body: `{"files":[{"name":"geosite.dat","sha256":"not-a-sha","size":1}]}`, code: http.StatusOK, want: ErrAgentUnconfirmed},
		{name: "negative size", body: `{"files":[{"name":"geosite.dat","sha256":"` + strings.Repeat("a", 64) + `","size":-1}]}`, code: http.StatusOK, want: ErrAgentUnconfirmed},
		{name: "old agent", body: `{"error":"NOT_FOUND"}`, code: http.StatusNotFound, want: ErrAgentUnsupported},
		{name: "failed", body: `{"error":"ASSETS_READ_FAILED"}`, code: http.StatusInternalServerError, want: ErrAgentUnconfirmed},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := newTransportTestPKI(t)
			address := p.serve(t, func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(tc.code)
				_, _ = io.WriteString(w, tc.body)
			})
			tr, db := p.transport(t, address)
			_, err := tr.ListAssets(t.Context(), db.id)
			if !errors.Is(err, tc.want) {
				t.Fatalf("error=%v, want %v", err, tc.want)
			}
		})
	}
}

func TestPutAssetMTLSAndHash(t *testing.T) {
	p := newTransportTestPKI(t)
	nodeID := uuid.New()
	data := []byte("synthetic geo asset")
	digest := assetSHA(data)
	address := p.serve(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPut || r.URL.Path != "/assets/geosite.dat" || r.Header.Get("Content-Type") != "application/octet-stream" || r.Header.Get("X-Content-Sha256") != digest {
			t.Errorf("unexpected PUT request: %s %s content-type=%q sha=%q", r.Method, r.URL.Path, r.Header.Get("Content-Type"), r.Header.Get("X-Content-Sha256"))
		}
		got, _ := io.ReadAll(r.Body)
		if string(got) != string(data) {
			t.Errorf("body mismatch: %q", got)
		}
		_ = json.NewEncoder(w).Encode(AssetFile{Name: "geosite.dat", Sha256: digest, Size: int64(len(data))})
	})
	tr, db := p.transport(t, address)
	db.id = nodeID
	got, err := tr.PutAsset(t.Context(), nodeID, "geosite.dat", data, digest)
	if err != nil {
		t.Fatal(err)
	}
	if got.Name != "geosite.dat" || got.Sha256 != digest || got.Size != int64(len(data)) {
		t.Fatalf("asset response mismatch: %+v", got)
	}
}

func TestPutAssetValidatesBeforeNetwork(t *testing.T) {
	p := newTransportTestPKI(t)
	var calls atomic.Int32
	address := p.serve(t, func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusInternalServerError)
	})
	tr, db := p.transport(t, address)
	data := []byte("asset")
	for _, tc := range []struct {
		name string
		body []byte
		sha  string
	}{
		{name: "not ours", body: data, sha: assetSHA(data)},
		{name: "wrong hash", body: data, sha: strings.Repeat("a", 64)},
		{name: "oversized", body: make([]byte, maxAssetBytes+1), sha: strings.Repeat("a", 64)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			name := tc.name
			if name != "not ours" {
				name = "geosite.dat"
			}
			_, err := tr.PutAsset(t.Context(), db.id, name, tc.body, tc.sha)
			if !errors.Is(err, errInvalidAssetCommand) {
				t.Fatalf("error=%v, want local validation", err)
			}
		})
	}
	if calls.Load() != 0 {
		t.Fatalf("invalid commands reached agent: %d", calls.Load())
	}
}

func TestPutAssetRejectsBadAgentReply(t *testing.T) {
	p := newTransportTestPKI(t)
	data := []byte("asset")
	digest := assetSHA(data)
	address := p.serve(t, func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(AssetFile{Name: "geoip.dat", Sha256: digest, Size: int64(len(data))})
	})
	tr, db := p.transport(t, address)
	_, err := tr.PutAsset(t.Context(), db.id, "geosite.dat", data, digest)
	if !errors.Is(err, ErrAgentUnconfirmed) {
		t.Fatalf("error=%v, want unconfirmed", err)
	}
}

func TestPutAssetZeroByteAndRedirectIsNotRetried(t *testing.T) {
	p := newTransportTestPKI(t)
	var calls atomic.Int32
	address := p.serve(t, func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.Method != http.MethodPut || r.URL.Path != "/assets/geosite.dat" || r.Header.Get("Content-Type") != "application/octet-stream" || r.Header.Get("X-Content-Sha256") != assetSHA(nil) {
			t.Errorf("unexpected zero-byte PUT: %s %s content-type=%q sha=%q", r.Method, r.URL.Path, r.Header.Get("Content-Type"), r.Header.Get("X-Content-Sha256"))
		}
		body, err := io.ReadAll(r.Body)
		if err != nil || len(body) != 0 {
			t.Errorf("zero-byte body length: %d, err=%v", len(body), err)
		}
		http.Redirect(w, r, "/assets/geoip.dat", http.StatusTemporaryRedirect)
	})
	tr, db := p.transport(t, address)
	_, err := tr.PutAsset(t.Context(), db.id, "geosite.dat", nil, assetSHA(nil))
	if !errors.Is(err, ErrAgentUnconfirmed) {
		t.Fatalf("error=%v, want unconfirmed", err)
	}
	if calls.Load() != 1 {
		t.Fatalf("redirect caused a second request: %d", calls.Load())
	}
}
