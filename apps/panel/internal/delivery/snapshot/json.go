package snapshot

import (
	"encoding/json"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/httpjson"
)

// PublicJSONFields validates the finite set of endpoint metadata whose type,
// array order or null/absent distinction the URL projection cannot represent.
func PublicJSONFields(data json.RawMessage) map[string]json.RawMessage {
	if len(data) == 0 || len(data) > 32768 {
		return nil
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(data, &fields) != nil {
		return nil
	}
	for _, k := range []string{"alpn", "disableForFormats"} {
		var vals []*string
		if json.Unmarshal(fields[k], &vals) != nil || vals == nil {
			return nil
		}
		for _, v := range vals {
			if v == nil {
				return nil
			}
		}
	}
	var engine, layer string
	var insecure *bool
	if json.Unmarshal(fields["engine"], &engine) != nil || engine == "" ||
		json.Unmarshal(fields["securityLayer"], &layer) != nil || (layer != "default" && layer != "tls" && layer != "none") ||
		json.Unmarshal(fields["allowInsecure"], &insecure) != nil || insecure == nil {
		return nil
	}
	for k, v := range fields {
		switch k {
		case "alpn", "disableForFormats", "allowInsecure", "engine", "securityLayer":
		case "obfsState":
			if string(v) != `"null"` && string(v) != `"empty"` && string(v) != `"unavailable"` {
				return nil
			}
		case "publicKey", "shortId", "sni", "flow", "fingerprint", "path", "hostHeader", "serviceName", "xhttpMode", "portHoppingStart", "portHoppingEnd", "mtu":
			switch v[0] {
			case '{', '[':
				return nil
			case '"', 'n', 't', 'f': // string, null, boolean
			default:
				number := jsNumericParameter(v)
				switch number {
				case "":
					return nil
				case "Infinity", "-Infinity":
					fields[k] = json.RawMessage("null")
				default:
					fields[k] = json.RawMessage(number)
				}
			}
		default:
			return nil
		}
	}
	return fields
}

// JSONEndpointFields builds the immutable mirror view. Check certificates on the
// wire as well as in PostgreSQL before an authorized client can receive one.
func (h DirectHost) JSONEndpointFields() map[string]json.RawMessage {
	if h.Full == nil || (h.Hysteria != nil && h.Hysteria.PinSHA256 != "" && !validPublicCertificateChain(h.Full.HysteriaCertPEM)) {
		return nil
	}
	return PublicJSONFields(h.Full.PublicJSON)
}

func projectPublicJSON(data []byte) json.RawMessage {
	fields := PublicJSONFields(data)
	if fields == nil {
		return nil
	}
	b, err := httpjson.Marshal(fields)
	if err != nil || len(b) > 32768 {
		return nil
	}
	return b
}
