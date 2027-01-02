package render_test

import (
	"bytes"
	"compress/zlib"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"testing"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/render"
)

const awgObf = `{"jc":2,"jmin":12,"jmax":35,"s1":99,"s2":76,"s3":0,"s4":0,"h1":10,"h2":11,"h3":12,"h4":13,"i1":"<r 10>","i2":""}`
const awgGeometry = `{"mtu":1280,"jc":3,"jmin":5,"jmax":7,"s1":20,"s2":21,"s3":22,"s4":23,"h1":"1-2","h2":"3-4","h3":"5-6","h4":"7-8","i1":"<rc 12>","headerProtectionKey":"AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=","contentPaddingAddition":"1-3","rekeyAfterTime":"60-90","rekeyTimeout":"3-6","rejectAfterTime":"90-120","keepaliveTimeout":"20-30","maxHandshakeAttempts":"8-10","randomTrailers":true}`

func TestAWGClientExportsPreparedTunnel(t *testing.T) {
	for _, three := range []bool{false, true} {
		p := &render.AWGProfile{ServerPublicKey: "fixture-public", Obfuscation: json.RawMessage(awgObf)}
		if three {
			p.Geometry3 = json.RawMessage(awgGeometry)
		}
		raw, err := json.Marshal(p)
		if err != nil {
			t.Fatal(err)
		}
		p = render.ParseAWGProfile(raw, three)
		if p == nil {
			t.Fatal("client projection rejected")
		}
		c := render.AWGClient{Profile: p, Generation3: three, Host: "wg.example", Port: 443, Name: "North", PrivateKey: "fixture-client", IP: "10.0.0.2"}
		conf, err := c.WGConf()
		if err != nil || !strings.HasPrefix(conf, "[Interface]\nPrivateKey = fixture-client\nAddress = 10.0.0.2/32\n") ||
			!strings.HasSuffix(conf, "\n[Peer]\nPublicKey = fixture-public\nAllowedIPs = 0.0.0.0/0, ::/0\nEndpoint = wg.example:443\nPersistentKeepalive = 25\n") ||
			strings.Contains(conf, "I2 =") {
			t.Fatalf("incomplete client file, generation 3=%v", three)
		}
		if three {
			if !strings.Contains(conf, "MTU = 1280\nJc = 3") || !strings.Contains(conf, "S3 = 22\nS4 = 23\nH1 = 1-2") || !strings.Contains(conf, "MaxHandshakeAttempts = 8-10\nRandomTrailers = on") {
				t.Fatal("missing generation 3 directives")
			}
		} else if strings.Contains(conf, "S3 =") || strings.Contains(conf, "MTU =") || !strings.Contains(conf, "H4 = 13\nI1 = <r 10>") {
			t.Fatal("incorrect generation 1 directives")
		}
		link, err := c.VPNLink()
		if err != nil {
			t.Fatal(err)
		}
		compressed, err := base64.RawURLEncoding.DecodeString(strings.TrimPrefix(link, "vpn://"))
		if err != nil || len(compressed) < 5 {
			t.Fatal("invalid key envelope")
		}
		reader, err := zlib.NewReader(bytes.NewReader(compressed[4:]))
		if err != nil {
			t.Fatal(err)
		}
		data, err := io.ReadAll(reader)
		reader.Close()
		if err != nil || uint32(len(data)) != binary.BigEndian.Uint32(compressed[:4]) {
			t.Fatal("incorrect Qt payload size")
		}
		var envelope struct {
			Description, DefaultContainer, HostName string
			Containers                              []struct {
				Container string
				AWG       struct {
					Third     bool   `json:"isThirdPartyConfig"`
					Last      string `json:"last_config"`
					Version   string `json:"protocol_version"`
					Port      string
					Transport string `json:"transport_proto"`
				}
			}
		}
		if json.Unmarshal(data, &envelope) != nil || len(envelope.Containers) != 1 || envelope.Description != "AmneziaWG North" || envelope.HostName != "wg.example" {
			t.Fatal("invalid container")
		}
		container := envelope.Containers[0]
		name := "amnezia-awg"
		if three {
			name += "2"
		}
		if envelope.DefaultContainer != name || container.Container != name || container.AWG.Transport != "udp" || container.AWG.Port != "443" || container.AWG.Third == three || (container.AWG.Version == "3.1") != three {
			t.Fatal("wrong protocol version or container name")
		}
		var inner map[string]any
		if json.Unmarshal([]byte(container.AWG.Last), &inner) != nil || inner["port"] != float64(443) || inner["client_ip"] != "10.0.0.2/32" || inner["client_priv_key"] != "fixture-client" || inner["server_pub_key"] != "fixture-public" || inner["persistent_keep_alive"] != "25" || inner["I2"] != nil || inner["psk_key"] != nil {
			t.Fatal("incorrect imported peer")
		}
		if (inner["HeaderProtectionKey"] != nil) != three || (inner["S4"] != nil) != three || inner["mtu"] != nil {
			t.Fatal("incorrect protocol directives")
		}
		fields, err := c.JSONFields()
		if err != nil || fields["allowedIp"] != "10.0.0.2/32" || fields["jc"] != float64(2) || fields["i5"] != "" || (fields["geometry3"] != nil) != three {
			t.Fatal("incorrect diagnostic client fields")
		}
		if three {
			p.GeometryHasExtra = true
			if _, err := c.JSONFields(); err == nil {
				t.Fatal("partially projected geometry passed as complete")
			}
			if _, err := c.WGConf(); err != nil {
				t.Fatal("unknown additional geometry field blocked the client config")
			}
		}
	}
}

func TestAWGLegacyOptionalPadding(t *testing.T) {
	var baselineConf, baselineLink string
	cases := []struct {
		name    string
		suffix  string
		present bool
		value   any
	}{
		{"missing", "", false, nil},
		{"null", `,"s3":null,"s4":null`, true, nil},
		{"zero", `,"s3":0,"s4":0`, true, float64(0)},
		{"positive", `,"s3":12,"s4":12`, true, float64(12)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			raw := `{"serverPublicKey":"fixture","obfuscation":{"jc":1,"jmin":2,"jmax":4,"s1":5,"s2":6,"h1":7,"h2":8,"h3":9,"h4":10` + tc.suffix + `}}`
			c := render.AWGClient{Profile: render.ParseAWGProfile([]byte(raw), false), Host: "host.example", Port: 1194, IP: "10.0.0.2", PrivateKey: "fixture-client"}
			fields, err := c.JSONFields()
			if err != nil {
				t.Fatal(err)
			}
			for _, k := range []string{"s3", "s4"} {
				if val, present := fields[k]; present != tc.present || val != tc.value {
					t.Fatalf("%s presence/value mismatch", k)
				}
			}
			conf, err := c.WGConf()
			if err != nil {
				t.Fatal(err)
			}
			link, err := c.VPNLink()
			if err != nil {
				t.Fatal(err)
			}
			if tc.name == "missing" {
				baselineConf, baselineLink = conf, link
			}
			if tc.name == "positive" {
				if !strings.Contains(conf, "S3 = 12\nS4 = 12\n") || link == baselineLink {
					t.Fatal("enabled optional directives disappeared")
				}
			} else if conf != baselineConf || link != baselineLink || strings.Contains(conf, "S3 =") || strings.Contains(conf, "S4 =") {
				t.Fatal("disabled directives changed the WG or AmneziaVPN document")
			}
		})
	}
}

func TestAWGRejectsNonClientInput(t *testing.T) {
	for _, raw := range []string{
		`{"serverPublicKey":"x","obfuscation":{"jc":{"nested":1}}}`,
		`{"serverPublicKey":"x","obfuscation":{"other":"unexpected"}}`,
		`{"serverPublicKey":"x","obfuscation":{"i1":"one\ntwo"}}`,
	} {
		if render.ParseAWGProfile([]byte(raw), false) != nil {
			t.Fatal("invalid client projection accepted")
		}
	}
	for _, ip := range []string{"", "::1", "host", "10.0.0.2/32"} {
		c := render.AWGClient{Profile: &render.AWGProfile{Obfuscation: json.RawMessage(awgObf)}, IP: ip, Port: 10, Host: "wg.example", PrivateKey: "fixture"}
		if _, err := c.WGConf(); err == nil {
			t.Fatal("invalid peer address accepted")
		}
	}
}

func TestAWGVPNEnvelopeJSONMatchesFastify(t *testing.T) {
	// SHA-256 from buildAmneziaVpnLink in the Fastify adapter, after qUncompress.
	fixtures := []struct {
		name         string
		outer, inner string
		generation3  bool
	}{
		{"legacy-padding-after-headers", "02093aae33a32c9b1e28ec9c2bfa07b5aa7cfc1cc1043c29d676334b4ecea32c", "85cc22769724d9ddd63ce76fc35543b4547d36fb24770afccce9439ff0ee35f4", false},
		{"generation3-padding-before-headers", "b29823f5acd172897c9355b1a47a92485519060ee06e34d42657b0c78e761aad", "70cf4e3ad75e29717459ec4b532c87c304d2aa69b9c8a10f4b32611ae248a938", true},
	}
	for _, fixture := range fixtures {
		t.Run(fixture.name, func(t *testing.T) {
			p := &render.AWGProfile{
				ServerPublicKey: "fixture-public",
				Obfuscation:     json.RawMessage(strings.Replace(awgObf, `"s3":0`, `"s3":42`, 1)),
			}
			if fixture.generation3 {
				p.Geometry3 = json.RawMessage(awgGeometry)
			}
			c := render.AWGClient{Profile: p, Generation3: fixture.generation3, Host: "wg.example", Port: 443,
				Name: "North\u2028 & \\u2029", PrivateKey: "fixture-client", IP: "10.0.0.2"}
			link, err := c.VPNLink()
			if err != nil {
				t.Fatal(err)
			}
			compressed, err := base64.RawURLEncoding.DecodeString(strings.TrimPrefix(link, "vpn://"))
			if err != nil || len(compressed) < 5 {
				t.Fatal("invalid qCompress envelope")
			}
			r, err := zlib.NewReader(bytes.NewReader(compressed[4:]))
			if err != nil {
				t.Fatal(err)
			}
			body, err := io.ReadAll(r)
			if closeErr := r.Close(); err != nil || closeErr != nil {
				t.Fatal("could not read the complete qCompress stream")
			}
			if uint32(len(body)) != binary.BigEndian.Uint32(compressed[:4]) {
				t.Fatal("qCompress length prefix mismatch")
			}
			var outer struct {
				Containers []struct {
					AWG struct {
						LastConfig string `json:"last_config"`
					}
				}
			}
			if err := json.Unmarshal(body, &outer); err != nil || len(outer.Containers) != 1 {
				t.Fatal("wrong VPN envelope")
			}
			if fmt.Sprintf("%x", sha256.Sum256(body)) != fixture.outer ||
				fmt.Sprintf("%x", sha256.Sum256([]byte(outer.Containers[0].AWG.LastConfig))) != fixture.inner {
				t.Fatal("decompressed envelope or last_config differs bytewise from Fastify")
			}
		})
	}
}
