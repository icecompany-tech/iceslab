package awgowner

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/netip"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/render"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/awgprofile"
	wire "github.com/icecompany-tech/iceslab/packages/contract"
)

func positiveField(raw []byte, key string) (int64, error) {
	fields, ok := strictObject(raw, map[string]struct{}{key: {}})
	if !ok || len(fields) != 1 {
		return 0, ErrResponse
	}
	var value int64
	if json.Unmarshal(fields[key], &value) != nil || value <= 0 {
		return 0, ErrResponse
	}
	return value, nil
}

func parseIssue(raw []byte, cfg Config, operation uuid.UUID, device Device) (int64, error) {
	if operation == uuid.Nil || cfg.BindingID == uuid.Nil || device.ID == uuid.Nil || device.Revision <= 0 ||
		!validAWGKey(device.PublicKey) || (device.PSKSHA256 != "" && !wire.ValidAWGPSKDigest(device.PSKSHA256)) {
		return 0, ErrResponse
	}
	allowed := map[string]struct{}{
		"operationId": {}, "host": {}, "bindingId": {}, "deliveryRevision": {},
		"revision": {}, "deviceId": {}, "publicKey": {}, "ip": {}, "port": {},
		"serverPublicKey": {}, "obfuscation": {},
	}
	if cfg.Generation3 {
		allowed["geometry3"] = struct{}{}
	}
	if device.PSKSHA256 != "" {
		allowed["pskSha256"] = struct{}{}
	}
	fields, ok := strictObject(raw, allowed)
	if !ok || len(fields) != len(allowed) {
		return 0, ErrResponse
	}
	if !uuidField(fields["operationId"], operation) || !uuidField(fields["bindingId"], cfg.BindingID) || !uuidField(fields["deviceId"], device.ID) {
		return 0, ErrResponse
	}
	if !stringField(fields["publicKey"], device.PublicKey) {
		return 0, ErrResponse
	}
	if device.PSKSHA256 != "" && !stringField(fields["pskSha256"], device.PSKSHA256) {
		return 0, ErrResponse
	}
	if device.PSKSHA256 == "" {
		if _, present := fields["pskSha256"]; present {
			return 0, ErrResponse
		}
	}
	revision, ok := positiveInteger(fields["revision"])
	if !ok || revision != device.Revision {
		return 0, ErrResponse
	}
	delivery, ok := positiveInteger(fields["deliveryRevision"])
	if !ok {
		return 0, ErrResponse
	}
	port, ok := positiveInteger(fields["port"])
	if !ok || port > 65535 {
		return 0, ErrResponse
	}
	if !canonicalIPv4(fields["host"]) || !canonicalIPv4(fields["ip"]) || !canonicalAWGServerKey(fields["serverPublicKey"]) {
		return 0, ErrResponse
	}
	var serverPublicKey string
	if err := json.Unmarshal(fields["serverPublicKey"], &serverPublicKey); err != nil || serverPublicKey == device.PublicKey {
		return 0, ErrResponse
	}
	obfuscationFields := map[string]struct{}{
		"jc": {}, "jmin": {}, "jmax": {}, "s1": {}, "s2": {}, "s3": {}, "s4": {},
		"h1": {}, "h2": {}, "h3": {}, "h4": {}, "i1": {}, "i2": {}, "i3": {}, "i4": {}, "i5": {},
	}
	geometryFields := map[string]struct{}{
		"mtu": {}, "jc": {}, "jmin": {}, "jmax": {}, "s1": {}, "s2": {}, "s3": {}, "s4": {},
		"h1": {}, "h2": {}, "h3": {}, "h4": {}, "i1": {}, "i2": {}, "i3": {}, "i4": {}, "i5": {},
		"headerProtectionKey": {}, "contentPaddingAddition": {}, "rekeyAfterTime": {}, "rekeyTimeout": {},
		"rejectAfterTime": {}, "keepaliveTimeout": {}, "maxHandshakeAttempts": {}, "randomTrailers": {},
	}
	if cfg.Generation3 {
		if fieldsObject, valid := strictObject(fields["obfuscation"], map[string]struct{}{}); !valid || len(fieldsObject) != 0 {
			return 0, ErrResponse
		}
		if _, valid := strictObject(fields["geometry3"], geometryFields); !valid {
			return 0, ErrResponse
		}
		if _, err := awgprofile.ParseGeometry3(fields["geometry3"]); err != nil {
			return 0, ErrResponse
		}
	} else if _, valid := strictObject(fields["obfuscation"], obfuscationFields); !valid {
		return 0, ErrResponse
	}
	profile := map[string]json.RawMessage{
		"serverPublicKey": fields["serverPublicKey"],
		"obfuscation":     fields["obfuscation"],
	}
	if cfg.Generation3 {
		profile["geometry3"] = fields["geometry3"]
	}
	profileRaw, err := json.Marshal(profile)
	if err != nil || render.ParseAWGProfile(profileRaw, cfg.Generation3) == nil {
		return 0, ErrResponse
	}
	return delivery, nil
}

func strictObject(raw []byte, allowed map[string]struct{}) (map[string]json.RawMessage, bool) {
	if !utf8.Valid(raw) {
		return nil, false
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	token, err := decoder.Token()
	if err != nil || token != json.Delim('{') {
		return nil, false
	}
	fields := make(map[string]json.RawMessage, len(allowed))
	for decoder.More() {
		token, err = decoder.Token()
		key, isString := token.(string)
		if err != nil || !isString {
			return nil, false
		}
		if _, ok := allowed[key]; !ok {
			return nil, false
		}
		if _, duplicate := fields[key]; duplicate {
			return nil, false
		}
		var value json.RawMessage
		if err = decoder.Decode(&value); err != nil || len(bytes.TrimSpace(value)) == 0 || bytes.Equal(bytes.TrimSpace(value), []byte("null")) {
			return nil, false
		}
		fields[key] = value
	}
	token, err = decoder.Token()
	if err != nil || token != json.Delim('}') {
		return nil, false
	}
	var trailing any
	if err = decoder.Decode(&trailing); err != io.EOF {
		return nil, false
	}
	return fields, true
}

func positiveInteger(raw json.RawMessage) (int64, bool) {
	var value int64
	if json.Unmarshal(raw, &value) != nil {
		return 0, false
	}
	return value, value > 0
}

func stringField(raw json.RawMessage, want string) bool {
	var value string
	return json.Unmarshal(raw, &value) == nil && value == want
}

func uuidField(raw json.RawMessage, want uuid.UUID) bool {
	var value string
	if json.Unmarshal(raw, &value) != nil {
		return false
	}
	id, err := uuid.Parse(value)
	return err == nil && id != uuid.Nil && id.String() == value && id == want
}

func canonicalIPv4(raw json.RawMessage) bool {
	var value string
	if json.Unmarshal(raw, &value) != nil {
		return false
	}
	ip, err := netip.ParseAddr(value)
	return err == nil && ip.Is4() && !ip.Is4In6() && ip.String() == value && awgprofile.ValidEndpointIPv4(ip)
}

func canonicalAWGServerKey(raw json.RawMessage) bool {
	var value string
	if json.Unmarshal(raw, &value) != nil {
		return false
	}
	return validAWGKey(value)
}

func validAWGKey(value string) bool {
	decoded, err := base64.StdEncoding.Strict().DecodeString(value)
	return err == nil && len(decoded) == 32 && !bytes.Equal(decoded, make([]byte, 32)) && base64.StdEncoding.EncodeToString(decoded) == value
}
