package parity_test

import (
	"crypto/sha256"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/mirror"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/render"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/snapshot"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/contract"
)

// The subscriber receives public links, not node addresses or tunnel details.
// This synthetic matrix covers the R1 2/3/5-node shapes and a squad grant while
// placing sentinel internal values in every metadata field that must not leak.
// It does not claim GRE packet forwarding; that requires the agreed PANEL/BACK
// fields and a Linux agent fixture.
func TestGREP1SubscriptionDoesNotLeakInternalAddresses(t *testing.T) {
	for _, nodeCount := range []int{2, 3, 5} {
		t.Run(fmt.Sprintf("%dnodes", nodeCount), func(t *testing.T) {
			const token = "synthetic-gre-r1-subscription-token"
			const deniedToken = "synthetic-gre-r1-subscription-denied-token"
			const squadID = "gre-r1-squad"
			const deniedSquadID = "gre-r1-denied-squad"
			const internal = "gre-r1-internal-10.23.0.1"
			now := time.Date(2026, time.December, 18, 0, 0, 0, 0, time.UTC)
			hosts := make([]snapshot.DirectHost, nodeCount)
			for i := range hosts {
				publicHost := fmt.Sprintf("r1-node-%d.example.test", i+1)
				hosts[i] = snapshot.DirectHost{
					ID:        fmt.Sprintf("gre-r1-host-%d", i+1),
					ProfileID: "gre-r1-profile",
					BindingID: "gre-r1-binding",
					NodeID:    internal,
					Kind:      "vless",
					Remark:    fmt.Sprintf("GRE R1 node %d", i+1),
					Link: render.RealityLink{
						UUID:          fmt.Sprintf("10000000-0000-4000-8000-%012d", i+1),
						Host:          publicHost,
						Port:          24443 + i,
						Name:          fmt.Sprintf("GRE R1 %d", i+1),
						SecurityLayer: "none",
					},
				}
			}
			user := contract.UserRecord{
				ID: "gre-r1-user", Username: "synthetic", Status: "active", SquadIDs: []string{squadID},
				TokenSHA256: fmt.Sprintf("%x", sha256.Sum256([]byte(token))),
				Credentials: contract.Credentials{XrayUUID: "20000000-0000-4000-8000-000000000001"},
			}
			deniedUser := contract.UserRecord{
				ID: "gre-r1-denied-user", Username: "synthetic-denied", Status: "active", SquadIDs: []string{deniedSquadID},
				TokenSHA256: fmt.Sprintf("%x", sha256.Sum256([]byte(deniedToken))),
				Credentials: contract.Credentials{XrayUUID: "20000000-0000-4000-8000-000000000002"},
			}
			s := snapshot.Snapshot{
				Format: snapshot.FormatVersion, BuiltAt: now,
				Users: []contract.UserRecord{user, deniedUser},
				Squads: []contract.SquadRecord{
					{ID: squadID, HostGrant: &contract.SquadHostGrant{ProfileIDs: []string{"gre-r1-profile"}, HostIDs: hostIDs(hosts)}},
					{ID: deniedSquadID, HostGrant: &contract.SquadHostGrant{ProfileIDs: []string{"gre-r1-profile"}, HostIDs: nil}},
				},
				DirectHosts: hosts,
				DirectSettings: &snapshot.DirectSettings{Full: &snapshot.FullSettings{
					ClientFormats: true, RoutingPreset: "proxy-all",
					RequestPolicy: &snapshot.RequestPolicy{
						ExtendedFrames: true, DefaultFormat: "xrayjson",
						TemplateNames: map[snapshot.TemplateKey]struct{}{},
						Templates:     map[string]map[string]snapshot.RequestTemplate{},
					},
				}},
			}
			m := mirror.New(kernel.FixedClock(now))
			if err := m.Apply("gre-r1-synthetic", s, nil); err != nil {
				t.Fatalf("apply synthetic snapshot: %v", err)
			}
			body, err := m.DirectBody(token, "raw")
			if err != nil {
				t.Fatalf("render synthetic subscription: %v", err)
			}
			text := string(body)
			if text == "" {
				t.Fatal("subscription is empty")
			}
			if strings.Contains(text, internal) || strings.Contains(text, "10.23.0.1") {
				t.Fatalf("subscription leaked an internal sentinel")
			}
			for i := range hosts {
				if !strings.Contains(text, hosts[i].Link.Host) {
					t.Fatalf("subscription omitted public host %q", hosts[i].Link.Host)
				}
			}
			deniedBody, err := m.DirectBody(deniedToken, "raw")
			if err != nil {
				t.Fatalf("denied squad subscription issuance: %v", err)
			}
			for i := range hosts {
				if strings.Contains(string(deniedBody), hosts[i].Link.Host) {
					t.Fatalf("denied squad received host %q", hosts[i].Link.Host)
				}
			}
			if len(deniedBody) != 0 {
				t.Fatalf("denied squad received non-empty subscription body: %q", deniedBody)
			}
		})
	}
}

func hostIDs(hosts []snapshot.DirectHost) []string {
	ids := make([]string, len(hosts))
	for i := range hosts {
		ids[i] = hosts[i].ID
	}
	return ids
}
