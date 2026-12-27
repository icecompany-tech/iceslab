package render_test

import (
	"bytes"
	"crypto/ecdh"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"image/png"
	"strings"
	"testing"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/render"
	"github.com/skip2/go-qrcode"
)

const deviceExportObfuscation = `{"jc":2,"jmin":12,"jmax":35,"s1":99,"s2":76,"s3":0,"s4":0,"h1":10,"h2":11,"h3":12,"h4":13,"i1":"<r 10>","i2":""}`

func TestAWGDeviceExportMatchesWGConfAndProducesPNG(t *testing.T) {
	clientPrivate, clientPublic := deviceExportKeyPair(t, 7)
	_, serverPublic := deviceExportKeyPair(t, 9)
	c := render.AWGClient{
		Profile: &render.AWGProfile{ServerPublicKey: serverPublic, Obfuscation: json.RawMessage(deviceExportObfuscation)},
		Host:    "wg.example.test", Name: "North", PrivateKey: clientPrivate, IP: "10.66.66.42", Port: 51820,
	}
	want, err := c.WGConf()
	if err != nil {
		t.Fatal(err)
	}
	conf, image, err := c.DeviceExport(clientPublic)
	if err != nil || conf != want || len(image) == 0 {
		t.Fatalf("device export mismatch: err=%v conf=%t png=%d", err, conf == want, len(image))
	}
	wantPNG, err := qrcode.Encode(want, qrcode.Medium, -6)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(image, wantPNG) {
		t.Fatal("device export PNG does not encode the returned configuration")
	}
	if !bytes.HasPrefix(image, []byte("\x89PNG\r\n\x1a\n")) {
		t.Fatal("device export is not a PNG")
	}
	if _, err := png.Decode(bytes.NewReader(image)); err != nil {
		t.Fatalf("decode device export PNG: %v", err)
	}
	if !strings.Contains(conf, "PrivateKey = "+clientPrivate+"\n") || !strings.Contains(conf, "PublicKey = "+serverPublic+"\n") {
		t.Fatal("WGConf omitted canonical key material")
	}
}

func TestAWGDeviceExportGeneration3MatchesWGConfAndProducesPNG(t *testing.T) {
	clientPrivate, clientPublic := deviceExportKeyPair(t, 17)
	_, serverPublic := deviceExportKeyPair(t, 19)
	_, geometryKey := deviceExportKeyPair(t, 23)
	c := render.AWGClient{
		Profile: &render.AWGProfile{
			ServerPublicKey: serverPublic,
			Obfuscation:     json.RawMessage(`{}`),
			Geometry3:       deviceExportGeometry3(t, geometryKey),
		},
		Generation3: true,
		Host:        "wg.example.test", Name: "North", PrivateKey: clientPrivate, IP: "10.66.66.42", Port: 51820,
	}
	want, err := c.WGConf()
	if err != nil {
		t.Fatal(err)
	}
	conf, image, err := c.DeviceExport(clientPublic)
	if err != nil || conf != want || len(image) == 0 {
		t.Fatalf("generation 3 device export mismatch: err=%v conf=%t png=%d", err, conf == want, len(image))
	}
	wantPNG, err := qrcode.Encode(want, qrcode.Medium, -6)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(image, wantPNG) {
		t.Fatal("generation 3 device export PNG does not encode the returned configuration")
	}
	for _, field := range []string{"MTU = 1380\n", "HeaderProtectionKey = " + geometryKey + "\n", "RandomTrailers = on\n"} {
		if !strings.Contains(conf, field) {
			t.Fatal("generation 3 configuration omitted a required field")
		}
	}
}

// These settings are well-formed JSON but cannot describe the interface
// the agent accepts. Do not emit an apparently usable file or QR for them.
func TestAWGDeviceExportGeneration3Bounds(t *testing.T) {
	private, public := deviceExportKeyPair(t, 40)
	_, server := deviceExportKeyPair(t, 41)
	_, material := deviceExportKeyPair(t, 42)
	for _, tc := range []struct {
		key     string
		invalid any
	}{
		{"jc", 65536}, {"mtu", 1279}, {"mtu", 1421}, {"s4", 61}, {"s3", 11}, {"s3", 108},
		{"jmin", 96}, {"jmax", 1001}, {"h2", "121-125"}, {"h1", "15"}, {"h2", "2147483648"},
		{"h2", "222-220"}, {"h2", "11-12-13"}, {"h2", "0222"}, {"h2", "222\n"},
		{"rekeyTimeout", "0"}, {"rejectAfterTime", "179"}, {"rekeyAfterTime", "10-210"},
		{"keepaliveTimeout", "202-203"}, {"contentPaddingAddition", "1-65536"},
		{"randomTrailers", false}, {"i1", strings.Repeat("a", 513)}, {"i1", nil}, {"i1", ""}, {"i1", "  "}, {"i2", "="}, {"i3", "!"}, {"i4", "["}, {"i5", ";"},
	} {
		t.Run(tc.key, func(t *testing.T) {
			g := deviceExportGeometry3Map(t, material)
			g[tc.key] = tc.invalid
			c := render.AWGClient{Profile: &render.AWGProfile{ServerPublicKey: server, Obfuscation: json.RawMessage("{}"), Geometry3: deviceExportGeometry3FromMap(t, g)}, Generation3: true, Host: "wg.example.test", Port: 51820, PrivateKey: private, IP: "10.66.66.42"}
			if conf, image, err := c.DeviceExport(public); err == nil || conf != "" || image != nil {
				t.Fatal("incompatible generation 3 material exported")
			}
		})
	}
}

func TestAWGDeviceExportEndpointValidation(t *testing.T) {
	private, public := deviceExportKeyPair(t, 43)
	_, server := deviceExportKeyPair(t, 44)
	base := render.AWGClient{
		Profile: &render.AWGProfile{ServerPublicKey: server, Obfuscation: json.RawMessage(deviceExportObfuscation)},
		Host:    "wg.example.test", Name: "North", PrivateKey: private, IP: "10.66.66.42", Port: 51820,
	}
	for _, host := range []string{"wg.example.test", "router", "127.0.0.1", "192.0.2.1"} {
		t.Run("accept "+host, func(t *testing.T) {
			c := base
			c.Host = host
			conf, image, err := c.DeviceExport(public)
			if err != nil || conf == "" || image == nil {
				t.Fatalf("valid endpoint was not exported: err=%v conf=%t png=%t", err, conf != "", image != nil)
			}
		})
	}
	for _, host := range []string{
		"https://wg.example.test", "user:pass@wg.example.test", "wg.example.test:51820",
		"999.999.999.999", "0.0.0.0", "224.0.0.1", "255.255.255.255", "::1", "[::1]", "127.1", "127", "2130706433",
		"wg example.test", "wg_example.test", "-wg.example.test", "wg-.example.test", "wg..example.test",
	} {
		t.Run("reject "+host, func(t *testing.T) {
			c := base
			c.Host = host
			conf, image, err := c.DeviceExport(public)
			if err == nil || conf != "" || image != nil {
				t.Fatalf("invalid endpoint returned partial material: err=%v conf=%t png=%t", err, conf != "", image != nil)
			}
		})
	}
}

func TestAWGDeviceExportRejectsInvalidGeneration3Material(t *testing.T) {
	clientPrivate, clientPublic := deviceExportKeyPair(t, 29)
	_, serverPublic := deviceExportKeyPair(t, 31)
	_, geometryKey := deviceExportKeyPair(t, 37)
	base := render.AWGClient{
		Profile: &render.AWGProfile{
			ServerPublicKey: serverPublic,
			Obfuscation:     json.RawMessage(`{}`),
			Geometry3:       deviceExportGeometry3(t, geometryKey),
		},
		Generation3: true,
		Host:        "wg.example.test", Name: "North", PrivateKey: clientPrivate, IP: "10.66.66.42", Port: 51820,
	}
	geometryWithoutTimer := deviceExportGeometry3Map(t, geometryKey)
	delete(geometryWithoutTimer, "maxHandshakeAttempts")
	geometryWithExtra := deviceExportGeometry3Map(t, geometryKey)
	geometryWithExtra["unexpected"] = "not allowed"
	cases := []struct {
		name string
		make func() (render.AWGClient, string)
	}{
		{"missing geometry", func() (render.AWGClient, string) {
			c := base
			c.Profile = base.Profile.Clone()
			c.Profile.Geometry3 = nil
			return c, clientPublic
		}},
		{"noncanonical geometry key", func() (render.AWGClient, string) {
			c := base
			c.Profile = base.Profile.Clone()
			c.Profile.Geometry3 = deviceExportGeometry3(t, strings.TrimRight(geometryKey, "="))
			return c, clientPublic
		}},
		{"zero geometry key", func() (render.AWGClient, string) {
			c := base
			c.Profile = base.Profile.Clone()
			c.Profile.Geometry3 = deviceExportGeometry3(t, base64.StdEncoding.EncodeToString(make([]byte, 32)))
			return c, clientPublic
		}},
		{"incomplete geometry", func() (render.AWGClient, string) {
			c := base
			c.Profile = base.Profile.Clone()
			c.Profile.Geometry3 = deviceExportGeometry3FromMap(t, geometryWithoutTimer)
			return c, clientPublic
		}},
		{"geometry injection", func() (render.AWGClient, string) {
			c := base
			c.Profile = base.Profile.Clone()
			c.Profile.Geometry3 = deviceExportGeometry3FromMap(t, geometryWithExtra)
			return c, clientPublic
		}},
		{"mixed legacy obfuscation", func() (render.AWGClient, string) {
			c := base
			c.Profile = base.Profile.Clone()
			c.Profile.Obfuscation = json.RawMessage(deviceExportObfuscation)
			return c, clientPublic
		}},
		{"generation 2 with geometry", func() (render.AWGClient, string) { c := base; c.Generation3 = false; return c, clientPublic }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c, public := tc.make()
			conf, image, err := c.DeviceExport(public)
			if err == nil || conf != "" || image != nil {
				t.Fatalf("invalid generation 3 export returned partial material: err=%v conf=%t png=%d", err, conf != "", len(image))
			}
		})
	}
}

func TestAWGDeviceExportRejectsUntrustedOrInjectedMaterialWithoutPartialOutput(t *testing.T) {
	clientPrivate, clientPublic := deviceExportKeyPair(t, 11)
	_, otherPublic := deviceExportKeyPair(t, 12)
	_, serverPublic := deviceExportKeyPair(t, 13)
	zeroKey := base64.StdEncoding.EncodeToString(make([]byte, 32))
	base := render.AWGClient{
		Profile: &render.AWGProfile{ServerPublicKey: serverPublic, Obfuscation: json.RawMessage(deviceExportObfuscation)},
		Host:    "wg.example.test", Name: "North", PrivateKey: clientPrivate, IP: "10.66.66.42", Port: 51820,
	}
	cases := []struct {
		name string
		make func() (render.AWGClient, string)
	}{
		{"mismatched valid public key", func() (render.AWGClient, string) { return base, otherPublic }},
		{"empty public key", func() (render.AWGClient, string) { return base, "" }},
		{"zero public key", func() (render.AWGClient, string) { return base, zeroKey }},
		{"raw URL private key", func() (render.AWGClient, string) {
			c := base
			c.PrivateKey = strings.TrimRight(clientPrivate, "=")
			return c, clientPublic
		}},
		{"zero private key", func() (render.AWGClient, string) { c := base; c.PrivateKey = zeroKey; return c, clientPublic }},
		{"server key is not X25519", func() (render.AWGClient, string) {
			c := base
			c.Profile = &render.AWGProfile{ServerPublicKey: "fixture-public", Obfuscation: append(json.RawMessage(nil), base.Profile.Obfuscation...)}
			return c, clientPublic
		}},
		{"generation 3", func() (render.AWGClient, string) { c := base; c.Generation3 = true; return c, clientPublic }},
		{"port is zero", func() (render.AWGClient, string) { c := base; c.Port = 0; return c, clientPublic }},
		{"port is out of range", func() (render.AWGClient, string) { c := base; c.Port = 65536; return c, clientPublic }},
		{"host newline injection", func() (render.AWGClient, string) {
			c := base
			c.Host = "wg.example.test\nAllowedIPs = 0.0.0.0/0"
			return c, clientPublic
		}},
		{"host directive injection", func() (render.AWGClient, string) {
			c := base
			c.Host = "wg.example.test;PrivateKey=bad"
			return c, clientPublic
		}},
		{"address is CIDR", func() (render.AWGClient, string) { c := base; c.IP = "10.66.66.42/32"; return c, clientPublic }},
		{"obfuscation newline", func() (render.AWGClient, string) {
			c := base
			c.Profile = &render.AWGProfile{ServerPublicKey: serverPublic, Obfuscation: json.RawMessage(`{"jc":2,"jmin":12,"jmax":35,"s1":99,"s2":76,"h1":10,"h2":11,"h3":12,"h4":13,"i1":"ok\nInjected"}`)}
			return c, clientPublic
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c, public := tc.make()
			conf, image, err := c.DeviceExport(public)
			if err == nil || conf != "" || image != nil {
				t.Fatalf("invalid export returned partial material: err=%v conf=%t png=%d", err, conf != "", len(image))
			}
		})
	}
}

func TestAWGDeviceExportPSKIsInLocalPeerConfigAndQR(t *testing.T) {
	for _, generation3 := range []bool{false, true} {
		t.Run(map[bool]string{false: "generation-1", true: "generation-3"}[generation3], func(t *testing.T) {
			clientPrivate, clientPublic := deviceExportKeyPair(t, 47)
			_, serverPublic := deviceExportKeyPair(t, 49)
			psk, digest := deviceExportPSK(t, 51)
			profile := &render.AWGProfile{ServerPublicKey: serverPublic, Obfuscation: json.RawMessage(deviceExportObfuscation)}
			if generation3 {
				profile.Obfuscation = json.RawMessage(`{}`)
				_, geometryKey := deviceExportKeyPair(t, 53)
				profile.Geometry3 = deviceExportGeometry3(t, geometryKey)
			}
			client := render.AWGClient{
				Profile: profile, Generation3: generation3, Host: "wg.example.test", Name: "North",
				PrivateKey: clientPrivate, IP: "10.66.66.42", Port: 51820, PSKSHA256: digest, PresharedKey: psk,
			}
			conf, image, err := client.DeviceExport(clientPublic)
			if err != nil || conf == "" || image == nil || !strings.Contains(conf, "PresharedKey = "+psk+"\n") {
				t.Fatalf("valid PSK export failed: err=%v conf=%t png=%t", err, conf != "", image != nil)
			}
			wantPNG, err := qrcode.Encode(conf, qrcode.Medium, -6)
			if err != nil || !bytes.Equal(image, wantPNG) {
				t.Fatal("PSK QR does not encode the exact local configuration")
			}
			fields, err := client.JSONFields()
			if err == nil || fields != nil {
				t.Fatal("JSONFields accepted a profile that requires a PSK")
			}
			link, err := client.VPNLink()
			if err == nil || link != "" {
				t.Fatal("VPNLink accepted a profile that requires a PSK")
			}
		})
	}
}

func TestAWGDeviceExportRejectsPSKWithoutPairOrWithKeyCollision(t *testing.T) {
	clientPrivate, clientPublic := deviceExportKeyPair(t, 57)
	_, serverPublic := deviceExportKeyPair(t, 59)
	psk, digest := deviceExportPSK(t, 61)
	base := render.AWGClient{
		Profile: &render.AWGProfile{ServerPublicKey: serverPublic, Obfuscation: json.RawMessage(deviceExportObfuscation)},
		Host:    "wg.example.test", Name: "North", PrivateKey: clientPrivate, IP: "10.66.66.42", Port: 51820,
		PSKSHA256: digest, PresharedKey: psk,
	}
	cases := []struct {
		name string
		make func() render.AWGClient
	}{
		{"missing raw key", func() render.AWGClient { c := base; c.PresharedKey = ""; return c }},
		{"missing digest", func() render.AWGClient { c := base; c.PSKSHA256 = ""; return c }},
		{"wrong digest", func() render.AWGClient { c := base; c.PSKSHA256 = strings.Repeat("0", 64); return c }},
		{"zero raw key", func() render.AWGClient {
			c := base
			c.PresharedKey = base64.StdEncoding.EncodeToString(make([]byte, 32))
			return c
		}},
		{"noncanonical raw key", func() render.AWGClient { c := base; c.PresharedKey = strings.TrimRight(psk, "="); return c }},
		{"PSK equals client private", func() render.AWGClient {
			c := base
			c.PresharedKey = clientPrivate
			c.PSKSHA256 = sha256HexForTest(t, clientPrivate)
			return c
		}},
		{"PSK equals server public", func() render.AWGClient {
			c := base
			c.PresharedKey = serverPublic
			c.PSKSHA256 = sha256HexForTest(t, serverPublic)
			return c
		}},
		{"PSK equals client public", func() render.AWGClient {
			c := base
			c.PresharedKey = clientPublic
			c.PSKSHA256 = sha256HexForTest(t, clientPublic)
			return c
		}},
		{"client and server public equal", func() render.AWGClient {
			c := base
			c.Profile = &render.AWGProfile{ServerPublicKey: clientPublic, Obfuscation: json.RawMessage(deviceExportObfuscation)}
			return c
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := tc.make()
			conf, image, err := c.DeviceExport(clientPublic)
			if err == nil || conf != "" || image != nil {
				t.Fatal("invalid PSK material returned partial export")
			}
			if _, err := c.JSONFields(); err == nil {
				t.Fatal("invalid PSK material passed JSONFields")
			}
		})
	}
}

func deviceExportKeyPair(t *testing.T, seed byte) (string, string) {
	t.Helper()
	privateBytes := make([]byte, 32)
	privateBytes[0], privateBytes[1], privateBytes[31] = 2, seed, 23
	private, err := ecdh.X25519().NewPrivateKey(privateBytes)
	if err != nil {
		t.Fatalf("create synthetic X25519 key: %v", err)
	}
	return base64.StdEncoding.EncodeToString(private.Bytes()), base64.StdEncoding.EncodeToString(private.PublicKey().Bytes())
}

func deviceExportGeometry3(t *testing.T, headerProtectionKey string) json.RawMessage {
	return deviceExportGeometry3FromMap(t, deviceExportGeometry3Map(t, headerProtectionKey))
}

func deviceExportGeometry3Map(t *testing.T, headerProtectionKey string) map[string]any {
	t.Helper()
	return map[string]any{
		"jc": 6, "jmin": 48, "jmax": 96, "s1": 24, "s2": 40, "s3": 18, "s4": 20, "i1": "<r 64>",
		"h1": "111-121", "h2": "222", "h3": "333", "h4": "444", "mtu": 1380,
		"headerProtectionKey":    headerProtectionKey,
		"contentPaddingAddition": "1-32", "rekeyAfterTime": "100-140", "rekeyTimeout": "5-8",
		"rejectAfterTime": "210-250", "keepaliveTimeout": "10-17", "maxHandshakeAttempts": "12-18",
		"randomTrailers": true,
	}
}

func deviceExportGeometry3FromMap(t *testing.T, geometry map[string]any) json.RawMessage {
	t.Helper()
	raw, err := json.Marshal(geometry)
	if err != nil {
		t.Fatalf("marshal synthetic generation 3 geometry: %v", err)
	}
	return raw
}

func deviceExportPSK(t *testing.T, seed byte) (string, string) {
	t.Helper()
	raw := make([]byte, 32)
	raw[0], raw[1], raw[31] = 7, seed, 29
	key := base64.StdEncoding.EncodeToString(raw)
	digest := sha256.Sum256(raw)
	return key, fmt.Sprintf("%x", digest)
}

func sha256HexForTest(t *testing.T, encoded string) string {
	t.Helper()
	raw, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		t.Fatal(err)
	}
	digest := sha256.Sum256(raw)
	return fmt.Sprintf("%x", digest)
}
