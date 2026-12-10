package render_test

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"testing"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/render"
)

func TestXKeenMatchesBlackholeGolden(t *testing.T) {
	all := defaultConfigFixtureEndpoints()
	all[5].Key = "n|cz-cascade|cz.example.com|443|xray|raw|route-1"
	all[6].Key = "n|cz-cascade|cz.example.com|443|xray|raw|route-2"

	domains := render.ConfigDomains{
		Direct: []string{"domain:direct.example", "plain.example"},
		Proxy:  []string{"proxied.example"},
		Block:  []string{"ads.example"},
	}
	own := []render.DeviceRouteRule{
		{Match: []string{"geosite:google", "example.io"}, Action: "direct"},
		{Match: []string{"10.0.0.0/8", "port:25"}, Action: "block"},
		{Match: []string{"geoip:us"}, Action: "proxy"},
	}
	// SHA-256 of the TypeScript XKeen fixtures in templates-default.golden.json.
	for _, set := range []struct {
		name string
		eps  []render.ConfigEndpoint
		want [4]string
	}{
		{"all", all, [4]string{
			"798a6b197e292570f133baf2182ed3899e9dee172afdb131fb8b9b24b04e65d3",
			"829cdd612bc7f9cf9703066f8238c3ac297494b8174273676ace1a031661af30",
			"e892d78afab9b2b86ce471c5191b99e407b705a3e06ecbe0b0929d0ce4b5e572",
			"94b72500608ac40b760d2a000f1b4be98338ce165ef7bb7776c4942e5a82ac29",
		}},
		{"none", nil, [4]string{
			"edc74a5b23597440908c796863deaca238754c3f24cf38554f90fc89eaec3317",
			"04f9f7c92563be04f1325c2d1a917f7563d15230c2b00e4df161b3065fbc782b",
			"43dd4b1b1e7d22ef1c4571e6ec367e56e2f471f86abb344d5cb5c668a0acd013",
			"e416f2efc8cd58676b4f587ca707a08167245a28a71b1738df01f2074b143ace",
		}},
		{"one", all[:1], [4]string{
			"da08310bde0b70b377ed568101d4f3d44da398fbbfb29fb44030cd9bd97c65c8",
			"6b40a1a60d9297dcd900b0f9432fd2e3d9ace5581811e98f6dc457b993c0f268",
			"d82d7a2e787164693f848fd74f0976d751503f18b89a3eace44cf61c11a1a821",
			"47c8d7b1f6d6c5551ebc655b837e6f032aca09e5dc9772b9371884a7b8899711",
		}},
	} {
		for i, preset := range []string{"proxy-all", "ru-split", "cn-split", "own"} {
			t.Run(set.name+"/"+preset, func(t *testing.T) {
				opts := render.ConfigOptions{Domains: domains}
				if preset == "own" {
					opts.OwnPresetRules = own
				} else {
					opts.RoutingPreset = preset
				}
				assertXKeenDigest(t, set.eps, opts, set.want[i])
			})
		}
	}

	// These fixtures use the TS single-config bytes with the router-owned
	// log and inbounds removed, as forRouter does for the code Default.
	for _, tc := range []struct {
		name string
		eps  []render.ConfigEndpoint
		opts render.ConfigOptions
		want string
	}{
		{"balancer", all, render.ConfigOptions{RoutingPreset: "ru-split", Bundle: "balancer"},
			"3fe93770e78149a8dde44ee5046d72e2dc46de012ad74f24ac958aeaa17cb851"},
		{"single-does-not-balance", all[:1], render.ConfigOptions{Bundle: "balancer"},
			"58274fc876df6bc545bb6135394a4b3815da0155a739aa3c3c79a294dbf9b67a"},
		{"fragment-and-custom-rules", all, render.ConfigOptions{
			RoutingPreset: "ru-split", TLSFragment: true, Domains: domains,
			CustomRules: []json.RawMessage{json.RawMessage(`{"type":"field","domain":["geosite:netflix"],"outboundTag":"direct"}`)},
		}, "4f24a0d9c2c75a5183b7e11f8b9f1956d56c061336e72bb400d4009561fb87aa"},
		{"empty-no-fragment-or-balancer", nil, render.ConfigOptions{
			TLSFragment: true, Bundle: "balancer", Domains: domains,
			CustomRules: []json.RawMessage{json.RawMessage(`{"type":"field","domain":["geosite:netflix"],"outboundTag":"direct"}`)},
		}, "aed7428660ba8ad165840b51b06d35649d47bf7253c8184863831bdac4dcd771"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assertXKeenDigest(t, tc.eps, tc.opts, tc.want)
		})
	}
}

func assertXKeenDigest(t *testing.T, eps []render.ConfigEndpoint, opts render.ConfigOptions, want string) {
	t.Helper()
	got, err := render.BuildXKeen(eps, opts)
	if err != nil {
		t.Fatal(err)
	}
	if digest := fmt.Sprintf("%x", sha256.Sum256([]byte(got))); digest != want {
		t.Fatalf("golden digest = %s; want %s", digest, want)
	}
}
