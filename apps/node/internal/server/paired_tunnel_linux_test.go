//go:build linux

package server

import (
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"testing"
	"time"

	"github.com/icecompany-tech/iceslab/apps/node/internal/dto"
)

// The local handoff represents the ordinary node's membership command.
// Use the published URI for the positive control and the same subscriber's
// credentials on the personal listener for the negative probe.
func pairedControlClient(t *testing.T, dir personalBridgeDir, binary, other, private string) *http.Client {
	t.Helper()
	var add dto.AddUserRequest
	if json.Unmarshal(dir.read(t, "control.add"), &add) != nil || add.UserID != other || add.Credentials.XrayUUID != other || add.InboundIDs == nil || len(*add.InboundIDs) != 1 {
		t.Fatal("invalid paired control command")
	}
	binding := bridgeUUID(t, (*add.InboundIDs)[0])
	profile := dir.profileAt(t, binding, "control.uri", 444)
	if profile.user.UserID != other || binding == private {
		t.Fatal("unrelated control profile required")
	}
	s := startU2LiveNode(t, binary, t.TempDir(), "127.0.0.1", 444, reserveU2LivePort(t))
	in := dto.InboundDto{ID: binding, Protocol: dto.ProtocolXray, Port: 444, Config: entryJSON(map[string]string{"inboundId": binding, "network": "raw", "security": "none", "subprotocol": "vless"})}
	entryCall(t, s, "/applyInbounds", dto.ApplyInboundsRequest{Inbounds: []dto.InboundDto{in}}, "", http.StatusOK)
	requireAWGMarker(t, entryCall(t, s, "/v2/reconcileUser", reconcileRequest{UserID: other, Revision: 1, Add: entryJSON(add)}, "", http.StatusOK), true)
	c, _ := personalSourceClient(t, binary, profile)
	return c
}

// The observer is in the same private namespace as the AWG test sink. A
// successful request must echo its fresh challenge. The observer independently
// checks the source IP and rejects any connection from the denied requests.
func pairedExitObserver(t *testing.T, dir personalBridgeDir, binary string, profile personalSourceProfile, client, ordinary *http.Client, crash func(func(string))) func() {
	t.Helper()
	if os.Getenv("ICESLAB_E4_AWG_PAIRED") != "1" {
		return func() {}
	}
	other := bridgeUUID(t, string(dir.read(t, "control.id")))
	if other == profile.user.UserID {
		t.Fatal("expected a different control subscriber")
	}
	second := pairedControlClient(t, dir, binary, other, profile.binding)
	profile.user.UserID, profile.user.XrayUUID = other, other
	foreign, alive := personalSourceClient(t, binary, profile)
	probe := func(phase string, active bool) {
		t.Helper()
		name := "probe-" + phase
		dir.wait(t, name, 45*time.Second)
		token := string(dir.read(t, name))
		if b, e := hex.DecodeString(token); e != nil || len(b) != 16 {
			t.Fatal("invalid paired challenge")
		}
		request := func(c *http.Client, label string, allowed bool) {
			t.Helper()
			id := label + "-" + token
			resp, err := c.Get("http://198.51.100.2:28082/" + id)
			if err != nil {
				if allowed {
					t.Fatalf("missing paired %s %s response", phase, label)
				}
				return
			}
			body, readErr := io.ReadAll(io.LimitReader(resp.Body, 100))
			if resp.Body.Close() != nil || !allowed || readErr != nil || resp.StatusCode != http.StatusOK || string(body) != id {
				t.Fatalf("unexpected paired %s %s response", phase, label)
			}
		}
		if !alive() {
			t.Fatal("control VLESS process unavailable")
		}
		request(foreign, "foreign", false)
		request(client, "personal", active)
		request(ordinary, "ordinary", true)
		request(second, "subscriber", true)
		if !alive() {
			t.Fatal("control VLESS process stopped")
		}
		dir.signal(t, name+".checked")
	}
	phases := []string{"triple", "moved", "reduced", "v3"}
	if os.Getenv("ICESLAB_E4_AWG_AB") == "1" {
		phases = []string{"active", "refused", "awg-off"}
	}
	for _, phase := range phases {
		probe(phase, true)
		if phase == "refused" && crash != nil {
			crash(func(name string) { probe(name, true) })
		}
	}
	return func() { probe("withdrawn", false) }
}
