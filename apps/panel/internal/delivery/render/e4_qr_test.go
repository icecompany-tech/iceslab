//go:build e4qr

package render_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"image"
	"image/draw"
	"image/png"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/render"
)

// Exercise a decoder independent of go-qrcode. The pinned decoder and synthetic PNG pixels
// enter the child process. Only a digest may come back.
func TestE4AWGQRRoundTrip(t *testing.T) {
	js := os.Getenv("ICESLAB_JSQR_PATH")
	if !filepath.IsAbs(js) {
		t.Fatal("set ICESLAB_JSQR_PATH to the absolute path of the jsQR 1.4.0 bundle")
	}
	src, err := os.ReadFile(js)
	const pinned = "bc40c8a15196236b2314db0856f72ca0b49980cd5413b8c852a7349f5fee0859"
	if err != nil || fmt.Sprintf("%x", sha256.Sum256(src)) != pinned {
		t.Fatal("unrecognized jsQR bundle")
	}
	for _, tc := range []struct {
		name    string
		v3, psk bool
	}{{"one", false, false}, {"one-psk", false, true}, {"three", true, false}, {"three-psk", true, true}} {
		t.Run(tc.name, func(t *testing.T) {
			priv, pub := deviceExportKeyPair(t, 47)
			_, server := deviceExportKeyPair(t, 49)
			p := &render.AWGProfile{ServerPublicKey: server, Obfuscation: json.RawMessage(deviceExportObfuscation)}
			if tc.v3 {
				p.Obfuscation = json.RawMessage("{}")
				_, geom := deviceExportKeyPair(t, 53)
				p.Geometry3 = deviceExportGeometry3(t, geom)
			}
			client := render.AWGClient{Profile: p, Generation3: tc.v3, Host: "wg.example.test", Name: "North", PrivateKey: priv, IP: "10.66.66.42", Port: 51820}
			if tc.psk {
				client.PresharedKey, client.PSKSHA256 = deviceExportPSK(t, 51)
			}
			v := render.AWGRouterVersion{DeviceID: uuid.New(), BindingID: uuid.New(), Revision: 1}
			first := routerProfile(t, client, pub, v, nil)
			assertQRRoundTrip(t, src, first)
			client.Host = "new.example.test"
			v.Revision++
			next := routerProfile(t, client, pub, v, &first)
			if next.Action != "endpoint" || next.Config == first.Config {
				t.Fatal("missing endpoint update")
			}
			assertQRRoundTrip(t, src, next)
		})
	}
}

func assertQRRoundTrip(t *testing.T, src []byte, p render.AWGRouterProfile) {
	t.Helper()
	img, err := png.Decode(bytes.NewReader(p.QR))
	if err != nil {
		t.Fatal("invalid QR PNG")
	}
	rgba := image.NewRGBA(img.Bounds())
	draw.Draw(rgba, rgba.Bounds(), img, image.Point{}, draw.Src)
	const read = `
 const data = require('node:fs').readFileSync(0);
 const size = Number(process.argv[1]);
 const context = {module: {exports: {}}, exports: {}};
 require('node:vm').runInNewContext(data.toString('utf8',0,size),context);
 const pixels = new Uint8ClampedArray(data.subarray(size));
 const qr = context.module.exports(pixels,Number(process.argv[2]),Number(process.argv[3]));
 if (!qr) process.exit(2);
 process.stdout.write(require('node:crypto').createHash('sha256').update(Buffer.from(qr.binaryData)).digest());
 `
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "node", "-e", read, strconv.Itoa(len(src)), strconv.Itoa(rgba.Rect.Dx()), strconv.Itoa(rgba.Rect.Dy()))
	cmd.Env = []string{"NODE_OPTIONS="}
	cmd.Stdin = io.MultiReader(bytes.NewReader(src), bytes.NewReader(rgba.Pix))
	got, err := cmd.Output()
	if err != nil {
		t.Fatalf("independent QR decoding failed (%dx%d)", rgba.Rect.Dx(), rgba.Rect.Dy())
	}
	want := sha256.Sum256([]byte(p.Config))
	if !bytes.Equal(got, want[:]) {
		t.Fatal("QR payload differs from profile")
	}
}
