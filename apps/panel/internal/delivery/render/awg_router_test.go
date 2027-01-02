package render_test

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/render"
)

func TestAWGRouterProfileUpdate(t *testing.T) {
	for _, generation3 := range []bool{false, true} {
		t.Run(map[bool]string{false: "generation-1", true: "generation-3"}[generation3], func(t *testing.T) {
			testAWGRouterProfileUpdate(t, generation3)
		})
	}
}

func TestAWGRouterProfilePSKChangeRequiresReimport(t *testing.T) {
	for _, generation3 := range []bool{false, true} {
		t.Run(map[bool]string{false: "generation-1", true: "generation-3"}[generation3], func(t *testing.T) {
			clientPrivate, clientPublic := deviceExportKeyPair(t, 97)
			_, serverPublic := deviceExportKeyPair(t, 99)
			psk, digest := deviceExportPSK(t, 101)
			profile := &render.AWGProfile{ServerPublicKey: serverPublic, Obfuscation: json.RawMessage(deviceExportObfuscation)}
			if generation3 {
				profile.Obfuscation = json.RawMessage(`{}`)
				_, geometryKey := deviceExportKeyPair(t, 103)
				profile.Geometry3 = deviceExportGeometry3(t, geometryKey)
			}
			client := render.AWGClient{Profile: profile, Generation3: generation3, Host: "wg.example.test", Name: "North", PrivateKey: clientPrivate, IP: "10.66.66.42", Port: 51820, PSKSHA256: digest, PresharedKey: psk}
			version := render.AWGRouterVersion{DeviceID: uuid.New(), BindingID: uuid.New(), Revision: 1}
			first := routerProfile(t, client, clientPublic, version, nil)
			psk2, digest2 := deviceExportPSK(t, 105)
			changed := client
			changed.PresharedKey, changed.PSKSHA256 = psk2, digest2
			version.Revision++
			next := routerProfile(t, changed, clientPublic, version, &first)
			if next.Action != "reimport" || !strings.Contains(next.Config, "PresharedKey = "+psk2+"\n") {
				t.Fatalf("PSK change action = %q, want reimport", next.Action)
			}
		})
	}
}

func testAWGRouterProfileUpdate(t *testing.T, generation3 bool) {
	clientPrivate, clientPublic := deviceExportKeyPair(t, 71)
	_, serverPublic := deviceExportKeyPair(t, 73)
	profile := &render.AWGProfile{
		ServerPublicKey: serverPublic,
		Obfuscation:     json.RawMessage(deviceExportObfuscation),
	}
	if generation3 {
		profile.Obfuscation = json.RawMessage(`{}`)
		_, geometryKey := deviceExportKeyPair(t, 79)
		profile.Geometry3 = deviceExportGeometry3(t, geometryKey)
	}
	client := render.AWGClient{
		Profile: profile, Generation3: generation3,
		Host: "wg.example.test", Name: "North", PrivateKey: clientPrivate,
		IP: "10.66.66.42", Port: 51820,
	}
	deviceID, bindingID := uuid.New(), uuid.New()
	version := render.AWGRouterVersion{DeviceID: deviceID, BindingID: bindingID, Revision: 1}

	imported := routerProfile(t, client, clientPublic, version, nil)
	if imported.Action != "import" {
		t.Fatalf("initial router action = %q, want import", imported.Action)
	}
	assertRouterProfile(t, client, clientPublic, imported)
	assertRouterJSONHidesMaterial(t, imported)

	version.Revision++
	unchanged := routerProfile(t, client, clientPublic, version, &imported)
	if unchanged.Action != "unchanged" {
		t.Fatalf("same material router action = %q, want unchanged", unchanged.Action)
	}
	assertRouterProfile(t, client, clientPublic, unchanged)

	endpoint := client
	endpoint.Host = "wg-alt.example.test"
	version.Revision++
	endpointProfile := routerProfile(t, endpoint, clientPublic, version, &unchanged)
	if endpointProfile.Action != "endpoint" {
		t.Fatalf("endpoint-only router action = %q, want endpoint", endpointProfile.Action)
	}
	assertRouterProfile(t, endpoint, clientPublic, endpointProfile)

	version.Revision++
	endpoint.Port++
	changedPort := routerProfile(t, endpoint, clientPublic, version, &endpointProfile)
	if changedPort.Action != "endpoint" {
		t.Fatal("port-only update needs endpoint change")
	}
	version.Revision++
	endpointUnchanged := routerProfile(t, endpoint, clientPublic, version, &changedPort)
	if endpointUnchanged.Action != "unchanged" {
		t.Fatalf("repeated endpoint router action = %q, want unchanged", endpointUnchanged.Action)
	}

	_, replacementServer := deviceExportKeyPair(t, 83)
	serverChanged := endpoint
	serverChanged.Profile = endpoint.Profile.Clone()
	serverChanged.Profile.ServerPublicKey = replacementServer
	version.Revision++
	serverProfile := routerProfile(t, serverChanged, clientPublic, version, &endpointUnchanged)
	if serverProfile.Action != "reimport" {
		t.Fatalf("server-key router action = %q, want reimport", serverProfile.Action)
	}
	assertRouterProfile(t, serverChanged, clientPublic, serverProfile)

	localPrivate, localPublic := deviceExportKeyPair(t, 89)
	localChanged := serverChanged
	localChanged.PrivateKey = localPrivate
	version.Revision++
	localProfile := routerProfile(t, localChanged, localPublic, version, &serverProfile)
	if localProfile.Action != "reimport" {
		t.Fatalf("local-key router action = %q, want reimport", localProfile.Action)
	}
	assertRouterProfile(t, localChanged, localPublic, localProfile)

	ipChanged := localChanged
	ipChanged.IP = "10.66.66.43"
	version.Revision++
	ipProfile := routerProfile(t, ipChanged, localPublic, version, &localProfile)
	if ipProfile.Action != "reimport" {
		t.Fatalf("IP router action = %q, want reimport", ipProfile.Action)
	}
	assertRouterProfile(t, ipChanged, localPublic, ipProfile)

	if generation3 {
		geometryChanged := ipChanged
		geometryChanged.Profile = ipChanged.Profile.Clone()
		geometryChanged.Profile.Geometry3 = json.RawMessage(strings.Replace(string(geometryChanged.Profile.Geometry3), `"mtu":1380`, `"mtu":1381`, 1))
		version.Revision++
		geometryProfile := routerProfile(t, geometryChanged, localPublic, version, &ipProfile)
		if geometryProfile.Action != "reimport" {
			t.Fatalf("geometry router action = %q, want reimport", geometryProfile.Action)
		}
		assertRouterProfile(t, geometryChanged, localPublic, geometryProfile)
		ipProfile = geometryProfile
	}

	// A version is a monotonic ACK fence. Replays, stale revisions and foreign
	// device/binding identities must fail before any export is returned.
	stale := version
	if stale.Revision == 0 {
		t.Fatal("fixture revision unexpectedly zero")
	}
	for name, candidate := range map[string]render.AWGRouterVersion{
		"replay":  stale,
		"stale":   render.AWGRouterVersion{DeviceID: deviceID, BindingID: bindingID, Revision: stale.Revision - 1},
		"device":  render.AWGRouterVersion{DeviceID: uuid.New(), BindingID: bindingID, Revision: stale.Revision + 1},
		"binding": render.AWGRouterVersion{DeviceID: deviceID, BindingID: uuid.New(), Revision: stale.Revision + 1},
	} {
		if got, err := client.RouterProfile(clientPublic, candidate, &ipProfile); err == nil || !emptyRouterProfile(got) {
			t.Fatalf("%s router fence accepted a result", name)
		}
	}
	for name, candidate := range map[string]render.AWGRouterVersion{
		"zero-device":   {BindingID: bindingID, Revision: stale.Revision + 1},
		"zero-binding":  {DeviceID: deviceID, Revision: stale.Revision + 1},
		"zero-revision": {DeviceID: deviceID, BindingID: bindingID},
	} {
		if got, err := client.RouterProfile(clientPublic, candidate, nil); err == nil || !emptyRouterProfile(got) {
			t.Fatalf("%s router input accepted a result", name)
		}
	}
}

func routerProfile(t *testing.T, client render.AWGClient, publicKey string, version render.AWGRouterVersion, previous *render.AWGRouterProfile) render.AWGRouterProfile {
	t.Helper()
	got, err := client.RouterProfile(publicKey, version, previous)
	if err != nil {
		t.Fatalf("router profile export failed: %v", err)
	}
	return got
}

func assertRouterProfile(t *testing.T, client render.AWGClient, publicKey string, got render.AWGRouterProfile) {
	t.Helper()
	wantConfig, err := client.WGConf()
	if err != nil || got.Config != wantConfig || len(got.QR) < 8 || !bytes.Equal(got.QR[:8], []byte("\x89PNG\r\n\x1a\n")) {
		t.Fatal("router profile does not match the canonical AWG export")
	}
	if _, _, err := client.DeviceExport(publicKey); err != nil {
		t.Fatal("router profile fixture is not a valid device export")
	}
}

func emptyRouterProfile(got render.AWGRouterProfile) bool {
	return got.Version == (render.AWGRouterVersion{}) && got.Config == "" && got.QR == nil && got.Action == ""
}

func assertRouterJSONHidesMaterial(t *testing.T, got render.AWGRouterProfile) {
	t.Helper()
	raw, err := json.Marshal(got)
	var fields map[string]json.RawMessage
	if err != nil || json.Unmarshal(raw, &fields) != nil || len(fields) != 2 || fields["version"] == nil || fields["action"] == nil {
		t.Fatal("router profile JSON exposes local material")
	}
}
