package server

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/node/internal/core"
	"github.com/icecompany-tech/iceslab/apps/node/internal/core/amneziawg"
)

type dualLeaseFence struct {
	mu     sync.Mutex
	iface  string
	leases []amneziawg.DeviceFenceLease
	fail   bool
}

func (g *dualLeaseFence) Replace(_ context.Context, iface string, leases []amneziawg.DeviceFenceLease) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	if iface != g.iface || leases == nil {
		return errors.New("unexpected lease scope")
	}
	g.leases = slices.Clone(leases)
	return nil
}

func (g *dualLeaseFence) Renew(ctx context.Context, iface string, leases []amneziawg.DeviceFenceLease, deadline time.Time) error {
	if !time.Now().Before(deadline) {
		return errors.New("expired renewal")
	}
	return g.Replace(ctx, iface, leases)
}

func (g *dualLeaseFence) DenyAll(ctx context.Context, iface string) error {
	return g.Replace(ctx, iface, []amneziawg.DeviceFenceLease{})
}

func (g *dualLeaseFence) Check(_ context.Context, iface string, leases []amneziawg.DeviceFenceLease) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.fail || iface != g.iface || !slices.Equal(g.leases, leases) {
		return errors.New("lease proof failed")
	}
	return nil
}

func (g *dualLeaseFence) setFailure(fail bool) {
	g.mu.Lock()
	g.fail = fail
	g.mu.Unlock()
}

func (g *dualLeaseFence) count() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return len(g.leases)
}

func TestAWGDualLeaseRoutesMTLS(t *testing.T) {
	logger := slog.New(slog.DiscardHandler)
	pld, trusted := shutdownTLS(t)
	profileA := uuid.MustParse(awgHTTPProfile)
	bindingA := uuid.MustParse(awgHTTPDefault)
	profileB := uuid.MustParse("aaaaaaaa-0000-4000-8000-000000000006")
	bindingB := uuid.MustParse(awgHTTPBinding)

	dual, err := NewAWGDevicesConfig(profileA, bindingA, amneziawg.Config{
		Inbound:    amneziawg.InboundConfig{Interface: "awg0"},
		ConfigPath: filepath.Join(t.TempDir(), "awg0.conf"), MultiDevice: true,
	}, logger)
	if err != nil {
		t.Fatal("create first AWG scope")
	}
	configureAWGHTTPTestBindings(t, dual.Adapter())
	dual, err = dual.WithSecondBinding(profileB, bindingB)
	if err != nil {
		t.Fatal("create second AWG scope")
	}
	gate0 := &dualLeaseFence{iface: "awg0"}
	gate3 := &dualLeaseFence{iface: "awg3"}
	dual, err = dual.WithDualDeviceLeases(t.Context(), gate0, gate3)
	if err != nil {
		t.Fatal("enroll independent AWG lease routes")
	}
	url := startAWGDevicesTestServer(t, Config{
		Logger: logger, Payload: pld, Adapters: []core.CoreAdapter{dual.Adapter()}, AWGDevices: dual,
	})
	client := http.Client{Transport: &http.Transport{TLSClientConfig: trusted, DisableKeepAlives: true}, Timeout: 3 * time.Second}
	t.Cleanup(client.Transport.(*http.Transport).CloseIdleConnections)

	post := func(path string, body []byte, want int) []byte {
		t.Helper()
		req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, url+path, bytes.NewReader(body))
		if err != nil {
			t.Fatal("build mTLS request")
		}
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal("send mTLS request")
		}
		data, readErr := io.ReadAll(resp.Body)
		closeErr := resp.Body.Close()
		if errors.Join(readErr, closeErr) != nil || resp.StatusCode != want {
			t.Fatalf("unexpected HTTP status: got %d want %d", resp.StatusCode, want)
		}
		return data
	}

	devicesA := []map[string]string{{"deviceId": awgHTTPDevice, "publicKey": awgHTTPTestKey(4), "allowedIp": "10.66.66.42"}}
	devicesB := []map[string]string{{"deviceId": "aaaaaaaa-0000-4000-8000-000000000007", "publicKey": awgHTTPTestKey(5), "allowedIp": "10.67.67.42"}}
	grantA := awgHTTPTestBodyForAdapter(t, dual.Adapter(), profileA.String(), bindingA.String(), 1, devicesA)
	grantB := awgHTTPTestBodyForAdapter(t, dual.Adapter(), profileB.String(), bindingB.String(), 1, devicesB)
	probe := func(raw []byte, profile, binding uuid.UUID) []byte {
		t.Helper()
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(raw, &fields); err != nil {
			t.Fatal("decode synthetic lease grant")
		}
		out, err := json.Marshal(map[string]any{
			"profileId": profile.String(), "bindingId": binding.String(),
			"bindingDigest": fields["bindingDigest"], "nonce": uuid.NewString(),
		})
		if err != nil {
			t.Fatal("encode synthetic readiness probe")
		}
		return out
	}

	post(awgDevicesReconcilePath, grantA, http.StatusNotFound)
	post(awgDeviceLeaseCheckPath, probe(grantA, profileA, bindingA), http.StatusOK)
	post(awgDeviceLeaseCheckPath, probe(grantB, profileB, bindingB), http.StatusOK)
	post(awgDeviceLeaseCheckPath, probe(grantA, profileB, bindingA), http.StatusForbidden)
	post(awgDeviceLeaseCheckPath, probe(grantA, profileB, bindingB), http.StatusConflict)
	mixed := bytes.Replace(grantA, []byte(profileA.String()), []byte(profileB.String()), 1)
	post(awgDeviceLeasePath, []byte(awgLeaseTestBody(string(mixed), 0, time.Now().Unix()+40)), http.StatusForbidden)

	issue := func(raw []byte, profile, binding uuid.UUID, prev, end int64) {
		t.Helper()
		body := []byte(awgLeaseTestBody(string(raw), prev, end))
		result := post(awgDeviceLeasePath, body, http.StatusOK)
		var receipt struct {
			awgDevicesReceipt
			ExpiresAt int64 `json:"expiresAt"`
		}
		hash := sha256.Sum256(body)
		if json.Unmarshal(result, &receipt) != nil || !receipt.OK || receipt.UserID.String() != awgHTTPUser || receipt.ProfileID != profile || receipt.BindingID != binding || receipt.Version != 1 || receipt.ExpiresAt != end || receipt.Digest != hex.EncodeToString(hash[:]) {
			t.Fatal("unexpected dual receipt")
		}
	}
	cutoffA := time.Now().Unix() + 40
	cutoffB := cutoffA + 10
	issue(grantA, profileA, bindingA, 0, cutoffA)
	issue(grantB, profileB, bindingB, 0, cutoffB)
	if gate0.count() != 1 || gate3.count() != 1 {
		t.Fatal("independent lease grants were not installed")
	}

	gate0.setFailure(true)
	post(awgDeviceLeaseCheckPath, probe(grantA, profileA, bindingA), http.StatusConflict)
	post(awgDeviceLeaseCheckPath, probe(grantB, profileB, bindingB), http.StatusOK)
	issue(grantB, profileB, bindingB, cutoffB, cutoffB+15)
	post(awgDeviceLeasePath, []byte(awgLeaseTestBody(string(grantB), cutoffA, cutoffB+25)), http.StatusConflict)
	gate0.setFailure(false)
	post(awgDeviceLeasePath, []byte(awgLeaseTestBody(string(awgHTTPTestBody(t, profileA.String(), bindingA.String(), 2, []map[string]string{})), 0, 0)), http.StatusOK)
	issue(grantB, profileB, bindingB, cutoffB, cutoffB+15)
	post(awgDeviceLeasePath, []byte(awgLeaseTestBody(string(grantA), 0, cutoffA)), http.StatusConflict)
	if gate0.count() != 0 || gate3.count() != 1 {
		t.Fatal("revoking one lease changed the other route")
	}
}
