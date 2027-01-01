package app

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/httpjson"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/contract"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/users"
)

const devicePath = "/v1/subscription/device"
const deviceRequestLimit = 8192

type devicePayload struct {
	UserID    uuid.UUID `json:"userId"`
	TokenHash string    `json:"tokenSha256"`
	HWID      string    `json:"device"`
	Family    string    `json:"clientFamily"`
}

type deviceAuthority interface {
	Authorize(context.Context, uuid.UUID, string, string, string, int) (contract.HWIDCheck, error)
}

type deviceAnswer struct {
	Status  string `json:"status"`
	Active  int    `json:"active"`
	Limit   *int32 `json:"limit"`
	Touched bool   `json:"touched,omitempty"`
}

type deviceAnswerWire struct {
	Status  string          `json:"status"`
	Active  *int            `json:"active"`
	Limit   *int32          `json:"limit"`
	Touched json.RawMessage `json:"touched,omitempty"`
}

// Registered only on the API listener that requires a client certificate.
func deviceHandler(store deviceAuthority, maxDevices int) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if r.Method != http.MethodPost {
			w.Header().Set("Allow", "POST")
			w.WriteHeader(405)
			return
		}
		var p devicePayload
		dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, deviceRequestLimit))
		dec.DisallowUnknownFields()
		if dec.Decode(&p) != nil || dec.Decode(new(any)) != io.EOF || p.UserID == uuid.Nil || len(p.TokenHash) != 64 || strings.ToLower(p.TokenHash) != p.TokenHash || len(p.Family) > 64 || len(p.HWID) > 255*3 {
			w.WriteHeader(400)
			return
		}
		if _, err := hex.DecodeString(p.TokenHash); err != nil {
			w.WriteHeader(400)
			return
		}
		check, err := store.Authorize(r.Context(), p.UserID, p.TokenHash, p.HWID, p.Family, maxDevices)
		if errors.Is(err, users.ErrHWIDUnauthorized) {
			w.WriteHeader(403)
			return
		}
		if err != nil {
			w.WriteHeader(503)
			return
		}
		httpjson.Write(w, 200, deviceAnswer(check))
	})
}

var (
	errDeviceOffline  = errors.New("subscription device authority is unreachable")
	errDeviceProtocol = errors.New("unexpected response from subscription device authority")
)

func askDevice(ctx context.Context, client *http.Client, endpoint string, p devicePayload) (contract.HWIDCheck, error) {
	var result contract.HWIDCheck
	b, err := json.Marshal(p)
	if err != nil {
		return result, errDeviceProtocol
	}
	limited, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(limited, http.MethodPost, endpoint, bytes.NewReader(b))
	if err != nil {
		return result, errDeviceProtocol
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return result, fmt.Errorf("check subscription device: %w", ctx.Err())
		}
		return result, errDeviceOffline
	}
	defer func() { _ = resp.Body.Close() }()
	switch resp.StatusCode {
	case 403:
		return result, users.ErrHWIDUnauthorized
	case 503:
		return result, errDeviceOffline
	case 200:
	default:
		return result, errDeviceProtocol
	}
	var out deviceAnswerWire
	data, err := io.ReadAll(io.LimitReader(resp.Body, 1025))
	if err != nil || len(data) > 1024 || json.Unmarshal(data, &out) != nil || out.Active == nil || *out.Active < 0 || (out.Status == "disabled" && *out.Active != 0) || (out.Limit != nil && *out.Limit < 0) || (out.Status != "allowed" && out.Status != "disabled" && out.Status != "denied") || (out.Status == "denied" && out.Limit == nil) {
		return result, errDeviceProtocol
	}
	switch string(out.Touched) {
	case "", "false":
	case "true":
		if out.Status != "allowed" {
			return result, errDeviceProtocol
		}
		result.Touched = true
	default:
		return result, errDeviceProtocol
	}
	result.Status, result.Active, result.Limit = out.Status, *out.Active, out.Limit
	return result, nil
}
