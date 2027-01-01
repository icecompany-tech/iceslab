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
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/node/internal/core"
	"github.com/icecompany-tech/iceslab/apps/node/internal/core/amneziawg"
)

type leaseTestGate struct {
	mu        sync.Mutex
	leases    []amneziawg.DeviceFenceLease
	failCheck bool
}

func (g *leaseTestGate) Replace(_ context.Context, iface string, leases []amneziawg.DeviceFenceLease) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	if iface != "awg3" || leases == nil {
		return errors.New("bad lease scope")
	}
	g.leases = slices.Clone(leases)
	return nil
}
func (g *leaseTestGate) Renew(ctx context.Context, iface string, leases []amneziawg.DeviceFenceLease, deadline time.Time) error {
	if !time.Now().Before(deadline) {
		return errors.New("too late")
	}
	return g.Replace(ctx, iface, leases)
}
func (g *leaseTestGate) DenyAll(ctx context.Context, iface string) error {
	return g.Replace(ctx, iface, []amneziawg.DeviceFenceLease{})
}
func (g *leaseTestGate) Check(_ context.Context, iface string, leases []amneziawg.DeviceFenceLease) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.failCheck || iface != "awg3" || !slices.Equal(g.leases, leases) {
		return errors.New("missing proof")
	}
	return nil
}

func TestAWGDeviceLeaseRoutesMTLS(t *testing.T) {
	logger := slog.New(slog.DiscardHandler)
	pld, trusted := shutdownTLS(t)
	opt, err := NewAWGDevicesConfig(uuid.MustParse(awgHTTPProfile), uuid.MustParse(awgHTTPBinding), amneziawg.Config{
		Inbound: amneziawg.InboundConfig{Interface: "awg0"}, ConfigPath: filepath.Join(t.TempDir(), "awg0.conf"), MultiDevice: true,
	}, logger)
	if err != nil {
		t.Fatal(err)
	}
	a := opt.Adapter()
	configureAWGHTTPTestBindings(t, a)
	gate := new(leaseTestGate)
	if _, err := opt.WithDeviceLeases(t.Context(), nil); err == nil {
		t.Fatal("leased route without gate")
	}
	leased, err := opt.WithDeviceLeases(t.Context(), gate)
	if err != nil {
		t.Fatal(err)
	}
	url := startAWGDevicesTestServer(t, Config{Logger: logger, Payload: pld, Adapters: []core.CoreAdapter{a}, AWGDevices: leased})
	transport := &http.Transport{TLSClientConfig: trusted, DisableKeepAlives: true}
	defer transport.CloseIdleConnections()
	client := http.Client{Transport: transport, Timeout: 3 * time.Second}
	send := func(path string, body []byte, status int, until int64) {
		t.Helper()
		req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, url+path, bytes.NewReader(body))
		if err != nil {
			t.Fatal("invalid test request")
		}
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal("mTLS request failed")
		}
		data, err := io.ReadAll(resp.Body)
		if errors.Join(err, resp.Body.Close()) != nil || resp.StatusCode != status {
			t.Fatalf("status %d, wanted %d", resp.StatusCode, status)
		}
		if bytes.Contains(data, []byte(awgHTTPTestKey(4))) || bytes.Contains(data, []byte("10.67.67.42")) {
			t.Fatal("peer leaked in response")
		}
		if status == 200 {
			digest := sha256.Sum256(body)
			if path == awgDeviceLeaseCheckPath {
				var ack map[string]any
				if json.Unmarshal(data, &ack) != nil || len(ack) != 2 || ack["ok"] != true || ack["digest"] != hex.EncodeToString(digest[:]) {
					t.Fatal("invalid readiness proof")
				}
				return
			}
			var ack struct {
				awgDevicesReceipt
				ExpiresAt *int64 `json:"expiresAt"`
			}
			var fields map[string]json.RawMessage
			if json.Unmarshal(data, &ack) != nil || json.Unmarshal(data, &fields) != nil || len(fields) != 7 ||
				!ack.OK || ack.Digest != hex.EncodeToString(digest[:]) || ack.UserID.String() != awgHTTPUser ||
				ack.ProfileID.String() != awgHTTPProfile || ack.BindingID.String() != awgHTTPBinding ||
				ack.ExpiresAt == nil || *ack.ExpiresAt != until || ack.Version != map[bool]int64{false: 1, true: 2}[until == 0] {
				t.Fatal("bad timed lease receipt")
			}
		}
	}
	grant := awgHTTPTestBodyForAdapter(t, a, awgHTTPProfile, awgHTTPBinding, 1, awgHTTPTestDevices())
	var config struct {
		Digest string `json:"bindingDigest"`
	}
	if json.Unmarshal(grant, &config) != nil || config.Digest == "" {
		t.Fatal("binding digest missing")
	}
	probe, err := json.Marshal(map[string]string{"profileId": awgHTTPProfile, "bindingId": awgHTTPBinding, "bindingDigest": config.Digest, "nonce": uuid.NewString()})
	if err != nil {
		t.Fatal(err)
	}
	send(awgDeviceLeaseCheckPath, probe, 200, 0)
	send(awgDeviceLeaseCheckPath, grant, 400, 0)
	send(awgDeviceLeaseCheckPath, bytes.Replace(probe, []byte(awgHTTPBinding), []byte(uuid.NewString()), 1), 403, 0)
	send(awgDeviceLeaseCheckPath+"?test", probe, 400, 0)
	first := time.Now().Unix() + 40
	cmd := func(prev, end int64) []byte { return []byte(awgLeaseTestBody(string(grant), prev, end)) }
	if runtime.GOOS == "linux" {
		// Use the managed route before any binding or CLI is started.
		// A v3 opt-in must not open the v2 endpoint while waiting for a push.
		pending, err := NewAWGDevicesConfig(uuid.MustParse(awgHTTPProfile), uuid.MustParse(awgHTTPBinding), amneziawg.Config{
			Inbound: amneziawg.InboundConfig{Interface: "awg0"}, ConfigPath: filepath.Join(t.TempDir(), "awg0.conf"), MultiDevice: true,
			AwgBin: "synthetic-awg", AwgQuickBin: "synthetic-quick", SystemctlBin: "synthetic-service",
		}, logger)
		if err != nil {
			t.Fatal("pending scope")
		}
		managed, err := pending.WithManagedDeviceLeases("awg3", strings.Repeat("a", 64))
		if err != nil {
			t.Fatal("managed startup")
		}
		activeURL := url
		url = startAWGDevicesTestServer(t, Config{Logger: logger, Payload: pld, Adapters: []core.CoreAdapter{managed.Adapter()}, AWGDevices: managed})
		send(awgDevicesReconcilePath, grant, 404, 0)
		send(awgDeviceLeaseCheckPath, probe, 409, 0)
		send(awgDeviceLeasePath, cmd(0, first), 409, 0)
		url = activeURL
	}
	send(awgDevicesReconcilePath, grant, 404, 0)
	send(awgDeviceLeasePath, grant, 400, 0)
	send(awgDeviceLeasePath, cmd(0, first-60), 400, 0)
	send(awgDeviceLeasePath, bytes.Replace(cmd(0, first), []byte(awgHTTPProfile), []byte(awgHTTPDefault), 1), 403, 0)
	send(awgDeviceLeasePath, cmd(0, first), 200, first)
	// A predecessor in the past can only be used to query an exact receipt.
	send(awgDeviceLeasePath, cmd(first-41, first+10), 409, 0)
	send(awgDeviceLeasePath, cmd(first-2, first+20), 409, 0)
	send(awgDeviceLeasePath, cmd(first, first+20), 200, first+20)
	send(awgDeviceLeasePath, append(cmd(first, first+20), ' '), 409, 0)
	gate.mu.Lock()
	gate.failCheck = true
	gate.mu.Unlock()
	send(awgDeviceLeaseCheckPath, probe, 409, 0)
	send(awgDeviceLeasePath, cmd(first, first+20), 409, 0)
	gate.mu.Lock()
	gate.failCheck = false
	gate.mu.Unlock()
	revoke := awgHTTPTestBody(t, awgHTTPProfile, awgHTTPBinding, 2, []map[string]string{})
	send(awgDeviceLeasePath, []byte(awgLeaseTestBody(string(revoke), 0, 0)), 200, 0)
	send(awgDeviceLeasePath, cmd(0, first), 409, 0)
	gate.mu.Lock()
	defer gate.mu.Unlock()
	if gate.leases == nil || len(gate.leases) != 0 {
		t.Fatal("withdrawal did not close the device")
	}
}
