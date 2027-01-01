package parity_test

import (
	"crypto/ecdh"
	"crypto/rand"
	"encoding/base64"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	panelapp "github.com/icecompany-tech/iceslab/apps/panel/internal/app"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/render"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/awgdevices"
)

// The private owner-side profiles cross only the disposable test bridge.
// B changes its advertised endpoint. A must keep its original endpoint.
func (s ownerSimulator) checkEndpointRefresh(t *testing.T, root string, a, b awgdevices.Device, secret, public, protection string, installed render.AWGRouterProfile, check func(string, ...awgdevices.Device)) {
	t.Helper()
	if os.Getenv("ICESLAB_E4_AWG_TUNNEL") != "1" || os.Getenv("ICESLAB_E4_AWG_OUTAGE") == "1" || installed.Action != "import" || installed.Version.Revision != 2 {
		t.Fatal("invalid initial endpoint test")
	}
	probe := func(name string, rev, attempt int64, peers ...awgdevices.Device) {
		t.Helper()
		receipt := s.receipt(t)
		if receipt.revision != rev || len(receipt.confirmed) != len(peers) {
			t.Fatal("endpoint receipt changed")
		}
		for _, d := range peers {
			if !slices.Contains(receipt.confirmed, d.DeviceID) {
				t.Fatal("endpoint device missing")
			}
		}
		cutoff := s.leaseReceipt(t, attempt, len(peers) > 0)
		check(name, peers...)
		stamp, err := os.ReadFile(filepath.Join(root, name+".until"))
		if err != nil || string(stamp) != strconv.FormatInt(cutoff, 10) {
			t.Fatal("endpoint deadline differs from node")
		}
		waitE4BridgeMarker(t, filepath.Join(root, name+".probed"))
	}
	probe("lease-active", 2, 2, a, b)
	s.endpoint.Host = netip.MustParseAddr("192.0.2.17")
	changed := s.routerExport(t, b, secret, public, protection, 51820, &installed)
	if changed.Action != "endpoint" || changed.Version.Revision != 3 || changed.Config != strings.Replace(installed.Config, "Endpoint = 192.0.2.1:51820", "Endpoint = 192.0.2.17:51820", 1) {
		t.Fatal("expected endpoint-only change")
	}
	writeTunnelProfiles(t, root, map[string]string{"changed.conf": changed.Config})
	probe("lease-endpoint", 3, 3, a, b)

	// Simulate a stale server public key on the router only. Do not rotate
	// the server's key or any other peer while testing full reimport.
	old, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal("generate stale test key")
	}
	stale := changed
	stale.Config = strings.Replace(changed.Config, "PublicKey = "+public+"\n", "PublicKey = "+base64.StdEncoding.EncodeToString(old.PublicKey().Bytes())+"\n", 1)
	restored := s.routerExport(t, b, secret, public, protection, 51820, &stale)
	if stale.Config == changed.Config || restored.Action != "reimport" || restored.Version.Revision != 4 || restored.Config != changed.Config {
		t.Fatal("stale key did not require full reimport")
	}
	writeTunnelProfiles(t, root, map[string]string{"stale.conf": stale.Config, "restored.conf": restored.Config})
	probe("lease-reimport", 4, 4, a, b)
	s.revoke(t, a)
	if err := panelapp.ReconcileAWGDevices(s.f.ctx, s.f.pool, s.agent); err != nil {
		t.Fatal("endpoint reduction failed")
	}
	probe("lease-reduced", 5, 5, b)
	s.assertDevice(t, a, true)
	s.assertDevice(t, b, false)
	s.revoke(t, b)
	if err := panelapp.ReconcileAWGDevices(s.f.ctx, s.f.pool, s.agent); err != nil {
		t.Fatal("endpoint withdrawal failed")
	}
	probe("lease-withdrawn", 6, 5)
	s.assertDevice(t, b, true)
}
