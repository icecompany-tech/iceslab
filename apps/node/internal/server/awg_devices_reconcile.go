package server

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/netip"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/node/internal/core/amneziawg"
)

const (
	awgDevicesReconcilePath = "/v2/reconcileAWGDevices"
	// 256 records with UUID/public-key/IP plus a 64-byte PSK fingerprint are
	// under 56 KiB in compact JSON; retain headroom while keeping the endpoint
	// bounded below the historical 64 KiB limit.
	maxAWGDevicesBody = 64 << 10
	maxAWGDevices     = 256
)

var errAWGDevicesBody = errors.New("invalid AWG device snapshot")

type awgDevicesCommand struct {
	user, profile, binding uuid.UUID
	version                int64
	bindingDigest          string
	devices                []amneziawg.UserDevice
}

type awgDevicesReceipt struct {
	OK        bool      `json:"ok"`
	UserID    uuid.UUID `json:"userId"`
	ProfileID uuid.UUID `json:"profileId"`
	BindingID uuid.UUID `json:"bindingId"`
	Version   int64     `json:"version"`
	Digest    string    `json:"digest"`
}

// awgDevicesReconcileHandler applies snapshots for users already authorized by
// the panel, within the fixed scope supplied by its caller.
func (s *Server) awgDevicesReconcileHandler(bindings [2]awgDevicesBinding, adapter *amneziawg.Adapter) http.HandlerFunc {
	return s.awgDeviceHandler(bindings, adapter, false)
}

func (s *Server) awgDeviceHandler(bindings [2]awgDevicesBinding, adapter *amneziawg.Adapter, leased bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if s.cfg.Payload == nil || !pinnedPanelClient(r, s.cfg.Payload.PanelClientFingerprint) {
			writeError(w, http.StatusForbidden, "PANEL_REQUIRED", "verified panel client required")
			return
		}
		if r.Method != http.MethodPost {
			w.Header().Set("Allow", http.MethodPost)
			writeError(w, http.StatusMethodNotAllowed, "METHOD_NOT_ALLOWED", "POST only")
			return
		}
		if r.URL.RawQuery != "" || r.URL.ForceQuery {
			writeError(w, http.StatusBadRequest, "INVALID_QUERY", "query parameters are not accepted")
			return
		}
		raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxAWGDevicesBody))
		if err != nil {
			var limit *http.MaxBytesError
			if errors.As(err, &limit) {
				writeError(w, http.StatusRequestEntityTooLarge, "BODY_TOO_LARGE", "request exceeds limit")
			} else {
				writeError(w, http.StatusBadRequest, "INVALID_BODY", "invalid AWG device snapshot")
			}
			return
		}
		if leased && r.URL.Path == awgDeviceLeaseCheckPath {
			checkAWGDeviceLease(w, r, raw, bindings, adapter)
			return
		}
		var cmd awgDevicesCommand
		var lease awgDeviceLeaseCommand
		var receiptOnly bool
		if leased {
			lease, err = decodeAWGDeviceLease(raw, time.Now())
			if errors.Is(err, errLeaseReceiptOnly) {
				receiptOnly = true
				err = nil
			}
			cmd = lease.snapshot
		} else {
			cmd, err = decodeAWGDevices(raw)
		}
		if err != nil {
			writeError(w, http.StatusBadRequest, "INVALID_BODY", "invalid AWG device snapshot")
			return
		}
		binding := awgDevicesBinding{profileID: cmd.profile, bindingID: cmd.binding}
		if adapter == nil || binding != bindings[0] && binding != bindings[1] {
			writeError(w, http.StatusForbidden, "AWG_DEVICES_SCOPE", "AWG device snapshot is outside the configured scope")
			return
		}
		sum := sha256.Sum256(raw)
		set := amneziawg.UserDeviceSet{UserID: cmd.user.String(), Version: uint64(cmd.version), Devices: cmd.devices}
		if leased {
			err = adapter.ApplyBindingDeviceLease(r.Context(), binding.bindingID.String(), set, cmd.bindingDigest, amneziawg.DeviceLeaseTiming{Previous: lease.previousExpiresAt, Expires: lease.expiresAt, Request: sum, ReceiptOnly: receiptOnly})
		} else {
			err = adapter.ApplyBindingDeviceSnapshotWithDigest(binding.bindingID.String(), set, cmd.bindingDigest)
		}
		if errors.Is(err, amneziawg.ErrMultiDeviceInvalid) {
			writeError(w, http.StatusBadRequest, "AWG_DEVICES_INVALID", "invalid AWG device snapshot")
			return
		}
		if err != nil {
			writeError(w, http.StatusConflict, "AWG_DEVICES_CONFLICT", "AWG device snapshot could not be applied")
			return
		}
		receipt := awgDevicesReceipt{OK: true, UserID: cmd.user, ProfileID: binding.profileID, BindingID: binding.bindingID,
			Version: cmd.version, Digest: hex.EncodeToString(sum[:])}
		if leased {
			writeJSON(w, http.StatusOK, struct {
				awgDevicesReceipt
				ExpiresAt int64 `json:"expiresAt"`
			}{receipt, lease.expiresAt})
			return
		}
		writeJSON(w, http.StatusOK, receipt)
	}
}

const awgDeviceLeaseCheckPath = "/v3/checkAWGDeviceLease"

func checkAWGDeviceLease(w http.ResponseWriter, r *http.Request, raw []byte, scopes [2]awgDevicesBinding, a *amneziawg.Adapter) {
	fields, err := readAWGDevicesObjectOptional(raw, []string{"profileId", "bindingId", "bindingDigest", "nonce"})
	profile, binding := decodeAWGDeviceUUID(fields["profileId"]), decodeAWGDeviceUUID(fields["bindingId"])
	var digest string
	if err != nil || !utf8.Valid(raw) || profile == uuid.Nil || binding == uuid.Nil || decodeAWGDeviceUUID(fields["nonce"]) == uuid.Nil || json.Unmarshal(fields["bindingDigest"], &digest) != nil || !validAWGBindingDigest(digest) {
		writeError(w, http.StatusBadRequest, "INVALID_BODY", "invalid lease check")
		return
	}
	wanted := awgDevicesBinding{profileID: profile, bindingID: binding}
	if wanted != scopes[0] && wanted != scopes[1] {
		writeError(w, http.StatusForbidden, "INVALID_SCOPE", "invalid lease scope")
		return
	}
	if a.CheckBindingDeviceLease(r.Context(), binding.String(), digest) != nil {
		writeError(w, http.StatusConflict, "LEASE_UNAVAILABLE", "lease readiness not confirmed")
		return
	}
	sum := sha256.Sum256(raw)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "digest": hex.EncodeToString(sum[:])})
}

func decodeAWGDevices(body []byte) (awgDevicesCommand, error) {
	var cmd awgDevicesCommand
	if !utf8.Valid(body) {
		return cmd, errAWGDevicesBody
	}
	fields, err := readAWGDevicesObjectOptional(body, []string{"userId", "profileId", "bindingId", "version", "devices"}, "bindingDigest")
	if err != nil {
		return cmd, err
	}
	cmd.user = decodeAWGDeviceUUID(fields["userId"])
	cmd.profile = decodeAWGDeviceUUID(fields["profileId"])
	cmd.binding = decodeAWGDeviceUUID(fields["bindingId"])
	if cmd.user == uuid.Nil || cmd.profile == uuid.Nil || cmd.binding == uuid.Nil ||
		json.Unmarshal(fields["version"], &cmd.version) != nil || cmd.version <= 0 {
		return cmd, errAWGDevicesBody
	}
	var devices []json.RawMessage
	if json.Unmarshal(fields["devices"], &devices) != nil || devices == nil || len(devices) > maxAWGDevices {
		return cmd, errAWGDevicesBody
	}
	if rawDigest, present := fields["bindingDigest"]; present && rawDigest != nil {
		if json.Unmarshal(rawDigest, &cmd.bindingDigest) != nil || !validAWGBindingDigest(cmd.bindingDigest) {
			return cmd, errAWGDevicesBody
		}
	} else if len(devices) > 0 {
		return cmd, errAWGDevicesBody
	}
	if len(devices) == 0 && cmd.bindingDigest != "" {
		return cmd, errAWGDevicesBody
	}
	ids := make(map[uuid.UUID]bool, len(devices))
	keys := make(map[string]bool, len(devices))
	addresses := make(map[netip.Addr]bool, len(devices))
	psks := make(map[string]bool, len(devices))
	cmd.devices = make([]amneziawg.UserDevice, 0, len(devices))
	for _, raw := range devices {
		fields, err := readAWGDevicesObjectOptional(raw, []string{"deviceId", "publicKey", "allowedIp"}, "pskSha256")
		if err != nil {
			return cmd, err
		}
		id := decodeAWGDeviceUUID(fields["deviceId"])
		var key, ip, pskSha256 string
		if id == uuid.Nil || json.Unmarshal(fields["publicKey"], &key) != nil || json.Unmarshal(fields["allowedIp"], &ip) != nil {
			return cmd, errAWGDevicesBody
		}
		if rawPSK, present := fields["pskSha256"]; present && rawPSK != nil {
			if json.Unmarshal(rawPSK, &pskSha256) != nil || !validAWGPSKSHA256(pskSha256) || psks[pskSha256] {
				return cmd, errAWGDevicesBody
			}
			psks[pskSha256] = true
		}
		decoded, keyErr := base64.StdEncoding.Strict().DecodeString(key)
		addr, ipErr := netip.ParseAddr(ip)
		if keyErr != nil || len(decoded) != 32 || base64.StdEncoding.EncodeToString(decoded) != key ||
			ipErr != nil || !addr.Is4() || addr.String() != ip || ids[id] || keys[key] || addresses[addr] {
			return cmd, errAWGDevicesBody
		}
		ids[id], keys[key], addresses[addr] = true, true, true
		cmd.devices = append(cmd.devices, amneziawg.UserDevice{DeviceID: id.String(), PublicKey: key, AllowedIP: ip, PSKSHA256: pskSha256})
	}
	return cmd, nil
}

func validAWGPSKSHA256(raw string) bool {
	if len(raw) != sha256.Size*2 || raw != strings.ToLower(raw) {
		return false
	}
	decoded, err := hex.DecodeString(raw)
	return err == nil && !bytes.Equal(decoded, make([]byte, sha256.Size))
}

func validAWGBindingDigest(raw string) bool {
	if len(raw) != sha256.Size*2 || raw != strings.ToLower(raw) {
		return false
	}
	_, err := hex.DecodeString(raw)
	return err == nil
}

func decodeAWGDeviceUUID(raw []byte) uuid.UUID {
	var text string
	if json.Unmarshal(raw, &text) != nil {
		return uuid.Nil
	}
	id, err := uuid.Parse(text)
	if err != nil || id.String() != text {
		return uuid.Nil
	}
	return id
}

func readAWGDevicesObjectOptional(body []byte, required []string, optional ...string) (map[string]json.RawMessage, error) {
	fields := make(map[string]json.RawMessage, len(required))
	for _, name := range required {
		fields[name] = nil
	}
	for _, name := range optional {
		if _, exists := fields[name]; !exists {
			fields[name] = nil
		}
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	if tok, err := dec.Token(); err != nil || tok != json.Delim('{') {
		return nil, errAWGDevicesBody
	}
	for dec.More() {
		tok, err := dec.Token()
		name, isString := tok.(string)
		previous, ok := fields[name]
		if err != nil || !isString || !ok || previous != nil {
			return nil, errAWGDevicesBody
		}
		var raw json.RawMessage
		if err := dec.Decode(&raw); err != nil || bytes.Equal(raw, []byte("null")) {
			return nil, errAWGDevicesBody
		}
		fields[name] = raw
	}
	if tok, err := dec.Token(); err != nil || tok != json.Delim('}') {
		return nil, errAWGDevicesBody
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, errAWGDevicesBody
	}
	for _, name := range required {
		if fields[name] == nil {
			return nil, errAWGDevicesBody
		}
	}
	return fields, nil
}
