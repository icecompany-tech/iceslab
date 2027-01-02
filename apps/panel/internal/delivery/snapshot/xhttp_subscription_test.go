package snapshot_test

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"go.yaml.in/yaml/v3"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/mirror"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/snapshot"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/contract"
)

func TestXHTTPBindingAliasesReachSubscription(t *testing.T) {
	ctx, tx, exec := projectionTables(t)
	node, profile, binding, host, user, squad := uuid.New(), uuid.New(), uuid.New(), uuid.New(), uuid.New(), uuid.New()
	exec(`INSERT INTO nodes(id,name,address,country_code,status) VALUES ($1,'XHTTP','192.0.2.15','DE','online')`, node)
	exec(`INSERT INTO profiles(id,protocol,enabled,config) VALUES ($1,'xray',true,
		'{"subprotocol":"vless","network":"raw","path":"/profile","security":"tls","tlsServerName":"tls.example","flow":""}')`, profile)
	exec(`INSERT INTO profile_node_bindings(id,profile_id,node_id,enabled,port) VALUES ($1,$2,$3,true,8443)`, binding, profile, node)
	exec(`INSERT INTO hosts(id,binding_id,remark,enabled,address_override,is_hidden) VALUES ($1,$2,'Default',true,'edge.example',false)`, host, binding)

	const token = "fixture-xhttp-binding"
	digest := sha256.Sum256([]byte(token))
	account := contract.UserRecord{ID: user.String(), Status: "active", TokenSHA256: hex.EncodeToString(digest[:]), SquadIDs: []string{squad.String()}}
	account.Credentials.XrayUUID = user.String()
	clock := kernel.FixedClock(time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC))

	for _, name := range []string{"xhttp", "splithttp", "XHTTP", "SplitHTTP"} {
		t.Run(name, func(t *testing.T) {
			exec(`UPDATE profile_node_bindings SET overrides=jsonb_build_object(
				'network',$2::text,'path','/binding','host','cdn.example','xhttpMode','stream-up',
				'tcpUserTimeout',120000,'tcpKeepAliveIdle',120,'tcpKeepAliveInterval',30)
				WHERE id=$1`, binding, name)
			hosts, err := snapshot.ReadDirectHosts(ctx, tx)
			if err != nil || len(hosts) != 1 {
				t.Fatalf("project binding: hosts=%d err=%v", len(hosts), err)
			}
			got := hosts[0]
			if got.Link.NetworkName() != "xhttp" || got.Link.Path != "/binding" || got.Link.HostHeader != "cdn.example" ||
				got.Link.XHTTPMode != "stream-up" || got.Full == nil ||
				string(snapshot.PublicJSONFields(got.Full.PublicJSON)["xhttpMode"]) != `"stream-up"` {
				t.Fatalf("incorrect projected XHTTP options: %+v", got.Link)
			}

			s := snapshot.Snapshot{
				Format: snapshot.FormatVersion, BuiltAt: clock.Now(),
				Users: []contract.UserRecord{account}, DirectHosts: hosts,
				Squads: []contract.SquadRecord{{ID: squad.String(), HostGrant: &contract.SquadHostGrant{
					ProfileIDs: []string{profile.String()}, HostIDs: []string{host.String()},
				}}},
				DirectSettings: &snapshot.DirectSettings{Full: &snapshot.FullSettings{
					ClientFormats: true, RoutingPreset: "proxy-all",
					RequestPolicy: &snapshot.RequestPolicy{DefaultFormat: "plain", ExtendedFrames: true},
				}},
			}
			m := mirror.New(clock)
			if err := m.Apply("fixture", s, nil); err != nil {
				t.Fatal(err)
			}
			baseline := make(map[string]string)
			for _, format := range []string{"raw", "plain", "xrayjson", "xrayjson-array", "mihomo", "stash"} {
				baseline[format], err = m.DirectBody(token, format)
				if err != nil || baseline[format] == "" {
					t.Fatal("missing baseline", format)
				}
			}
			exec(`UPDATE profile_node_bindings SET overrides=overrides - 'tcpUserTimeout' - 'tcpKeepAliveIdle' - 'tcpKeepAliveInterval' WHERE id=$1`, binding)
			s.DirectHosts, err = snapshot.ReadDirectHosts(ctx, tx)
			if err != nil || len(s.DirectHosts) != 1 {
				t.Fatal("cannot project cleared options")
			}
			fresh := mirror.New(clock)
			if err := fresh.Apply("cleared", s, nil); err != nil {
				t.Fatal(err)
			}
			for format, want := range baseline {
				if changed, err := fresh.DirectBody(token, format); err != nil || changed != want {
					t.Errorf("server socket options affected %s client material", format)
				}
			}
			raw, err := m.DirectBody(token, "raw")
			if err != nil {
				t.Fatal(err)
			}
			uri, err := url.Parse(strings.TrimSpace(raw))
			if err != nil || uri.Scheme != "vless" || uri.Host != "edge.example:8443" || uri.User == nil || uri.User.Username() != user.String() {
				t.Fatalf("missing VLESS endpoint: %v", err)
			}
			for k, want := range map[string]string{
				"type": "xhttp", "path": "/binding", "host": "cdn.example", "mode": "stream-up", "security": "tls", "sni": "tls.example",
			} {
				if got := uri.Query().Get(k); got != want {
					t.Errorf("URI %s = %q, want %q", k, got, want)
				}
			}

			plain, err := m.DirectBody(token, "plain")
			if err != nil || plain != base64.StdEncoding.EncodeToString([]byte(raw)) {
				t.Fatalf("plain subscription changed the XHTTP URI: %v", err)
			}
			for _, format := range []string{"mihomo", "stash"} {
				body, err := m.DirectBody(token, format)
				if err != nil {
					t.Fatalf("%s render: %v", format, err)
				}
				var config struct {
					Proxies []struct {
						Server, Network string
						XHTTP           struct{ Path, Host, Mode string } `yaml:"xhttp-opts"`
					}
				}
				if err := yaml.Unmarshal([]byte(body), &config); err != nil {
					t.Fatalf("%s decode: %v", format, err)
				}
				found := 0
				for _, proxy := range config.Proxies {
					if proxy.Server != "edge.example" {
						continue
					}
					found++
					if proxy.Network != "xhttp" || proxy.XHTTP.Path != "/binding" || proxy.XHTTP.Host != "cdn.example" || proxy.XHTTP.Mode != "stream-up" {
						t.Errorf("%s incorrect XHTTP proxy: %+v", format, proxy)
					}
				}
				if found != 1 {
					t.Errorf("%s projected %d XHTTP proxies, want one", format, found)
				}
			}

			type config struct {
				Outbounds []struct {
					Protocol       string
					StreamSettings struct {
						Network, Security string
						XHTTPSettings     struct{ Path, Host, Mode string }
						TLSSettings       struct{ ServerName string }
					}
				}
			}
			for _, format := range []string{"xrayjson", "xrayjson-array"} {
				body, err := m.DirectBody(token, format)
				if err != nil {
					t.Fatalf("%s render: %v", format, err)
				}
				if format == "xrayjson" {
					body = "[" + body + "]"
				}
				var configs []config
				if err := json.Unmarshal([]byte(body), &configs); err != nil {
					t.Fatalf("%s decode: %v", format, err)
				}
				found := 0
				for _, cfg := range configs {
					for _, out := range cfg.Outbounds {
						if out.Protocol != "vless" {
							continue
						}
						found++
						stream := out.StreamSettings
						x := stream.XHTTPSettings
						if stream.Network != "xhttp" || stream.Security != "tls" || stream.TLSSettings.ServerName != "tls.example" ||
							x.Path != "/binding" || x.Host != "cdn.example" || x.Mode != "stream-up" {
							t.Errorf("%s incorrect stream settings: %+v", format, stream)
						}
					}
				}
				if found != 1 || !strings.Contains(body, `"edge.example"`) {
					t.Errorf("%s projected %d VLESS outbounds, want one for edge.example", format, found)
				}
			}
		})
	}
}
