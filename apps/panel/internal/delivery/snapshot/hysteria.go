package snapshot

import (
	"encoding/json"
	"math"
	"net/netip"
	"regexp"
	"strconv"
	"strings"
	"unicode"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/render"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/names"
)

// The SQL projection already checks the engine and completeness of the TLS
// record. Never read a certificate or its private key into the publisher.
func hysteriaOptions(data []byte, nodeAddress string) *render.HysteriaOptions {
	var fields struct {
		Obfs, ServerUp, ServerDown json.RawMessage
		Start, End                 json.RawMessage
		TLSHost, Digest            string
	}
	if err := json.Unmarshal(data, &fields); err != nil {
		return nil
	}
	obfs, ok1 := truthyScalar(fields.Obfs)
	up, ok2 := truthyScalar(fields.ServerDown)
	down, ok3 := truthyScalar(fields.ServerUp)
	if !ok1 || !ok2 || !ok3 {
		return nil
	}
	opts := &render.HysteriaOptions{ObfsPassword: obfs, UpMbps: up, DownMbps: down}
	start, end := jsNumericParameter(fields.Start), jsNumericParameter(fields.End)
	if start != "" && end != "" {
		opts.PortRange = start + "-" + end
	}
	if fields.Digest != "" && fields.TLSHost != "" && fields.TLSHost == selfSignedHost(nodeAddress) {
		opts.PinSHA256 = fields.Digest
	}
	return opts
}

// Fastify tests bandwidth/obfs for JS truthiness before URLSearchParams
// coerces the scalar to a string. Do not serialize arbitrary stored objects.
func truthyScalar(raw json.RawMessage) (string, bool) {
	switch string(raw) {
	case "", "null", "false":
		return "", true
	case "true":
		return "true", true
	}
	if raw[0] == '"' {
		var s string
		err := json.Unmarshal(raw, &s)
		return s, err == nil
	}
	n := jsNumericParameter(raw)
	if n == "0" {
		return "", true
	}
	return n, n != ""
}

// JSON numbers read by Prisma become binary64 before String(number).
func jsNumericParameter(raw json.RawMessage) string {
	if len(raw) == 0 || (raw[0] != '-' && (raw[0] < '0' || raw[0] > '9')) {
		return ""
	}
	f, err := strconv.ParseFloat(string(raw), 64)
	switch {
	case math.IsInf(f, 1):
		return "Infinity"
	case math.IsInf(f, -1):
		return "-Infinity"
	case err != nil:
		return ""
	case f == 0:
		return "0"
	}
	b, _ := json.Marshal(f) // ECMAScript's fixed/exponential formatting for finite numbers.
	return string(b)
}

// Node net.isIP accepts a narrower IPv6 zone alphabet than netip.ParseAddr.
var nodeIPv6Zone = regexp.MustCompile(`^[0-9A-Za-z.:-]+$`)

func selfSignedHost(address string) string {
	// ECMAScript trim includes BOM but excludes Unicode NEL.
	address = strings.TrimFunc(address, func(r rune) bool { return r == '\ufeff' || (r != '\u0085' && unicode.IsSpace(r)) })
	bare := names.Lower(addressHost(address))
	if strings.HasPrefix(bare, "[") && strings.HasSuffix(bare, "]") {
		bare = bare[1 : len(bare)-1]
	}
	if strings.Contains(bare, ".") {
		ip, err := netip.ParseAddr(bare)
		if err != nil || (ip.Zone() != "" && !nodeIPv6Zone.MatchString(ip.Zone())) {
			return "" // ACME name under Fastify's isIP check.
		}
	}
	return bare
}
