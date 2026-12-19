package app

import (
	"context"
	"crypto/ecdh"
	"crypto/rand"
	"encoding/base64"
	"net/http"

	"github.com/danielgtaylor/huma/v2"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/httpjson"
)

type profileKeypairInput struct{ httpjson.Query }
type profileKeypairOutput struct {
	CacheControl string `header:"Cache-Control"`
	Body         struct {
		Private string `json:"privateKey"`
		Public  string `json:"publicKey"`
	}
}

func registerProfileKeypair(api huma.API) {
	op := huma.Operation{OperationID: "generateProfileKeypair", Method: http.MethodPost, Path: "/api/profiles/generate-keypair", DefaultStatus: 200, Summary: "Generate a fresh profile key pair", Tags: []string{"profiles"}, Parameters: []*huma.Param{httpjson.StringParam("protocol", false)}}
	huma.Register(api, op, func(_ context.Context, in *profileKeypairInput) (*profileKeypairOutput, error) {
		protocol, bad := in.OptionalEnum("protocol", []string{"xray", "amneziawg"})
		if bad != nil {
			return nil, httpjson.Refused(400, bad)
		}
		key, err := ecdh.X25519().GenerateKey(rand.Reader)
		if err != nil {
			return nil, createAnswer(500, "INTERNAL_ERROR", "Internal server error")
		}
		enc := base64.StdEncoding
		if protocol != nil && *protocol == "xray" {
			enc = base64.RawURLEncoding
		}
		result := &profileKeypairOutput{CacheControl: "private, no-store"}
		raw := key.Bytes()
		// Emit the same canonical WireGuard/X25519 scalar as the Node/OpenSSL generator.
		raw[0] &= 248
		raw[31] = raw[31]&127 | 64
		result.Body.Private = enc.EncodeToString(raw)
		result.Body.Public = enc.EncodeToString(key.PublicKey().Bytes())
		return result, nil
	})
}
