package contract_test

import (
	"strings"
	"testing"

	wire "github.com/icecompany-tech/iceslab/packages/contract"
)

// Literal examples from the v1 protocol, independent of the Go types.
const checkIn = `{"schema":1,"check":"catalog.region","version":3,"mode":"egress","nodeId":"exit-a","addressId":"ip-02","sourceIp":"10.0.0.12","expectedPublicIp":"203.0.113.7","params":{"url":"https://service.example/region","region":"CH"}}`
const checkOut = `{"status":"fail","value":"DE","reason":"region_mismatch","latencyMs":340,"evidence":{"httpStatus":200}}`

func TestCheckWireV1(t *testing.T) {
	in, err := wire.DecodeCheckInput([]byte(checkIn))
	if err != nil || in.Check != "catalog.region" || in.AddressID != "ip-02" || in.Version != 3 {
		t.Fatal("stdin v1 refused")
	}
	out, err := wire.DecodeCheckOutput([]byte(checkOut + "\n"))
	if err != nil || out.Status != "fail" || out.LatencyMS != 340 || string(out.Value) != `"DE"` {
		t.Fatal("stdout v1 refused")
	}
}
func TestCheckStrictInput(t *testing.T) {
	for _, x := range [][2]string{
		{`"schema":1`, `"schema":2`}, {`"version":3,`, ""}, {`"version":3`, `"version":"3"`},
		{`"version":3`, `"version":3,"version":4`}, {"expectedPublicIp", "ExpectedPublicIp"},
		{`"region":"CH"`, `"region":"CH","region":"DE"`}, {"egress", "direct"},
		{"10.0.0.12", "fe80::1%eth0"}, {"203.0.113.7", "10.0.0.1"},
		{`"nodeId":"exit-a"`, `"nodeId":null`}, {`"schema":1`, `"schema":1,"ttl":99`},
	} {
		if _, err := wire.DecodeCheckInput([]byte(strings.Replace(checkIn, x[0], x[1], 1))); err == nil {
			t.Errorf("accepted %q", x)
		}
	}
}
func TestCheckStrictOutput(t *testing.T) {
	for _, x := range [][2]string{
		{"fail", "stale"}, {"fail", "PASS"}, {"latencyMs", "latencyMS"}, {"340", "null"}, {"340", "-1"}, {`"latencyMs":340,`, ""},
		{`"DE"`, "null"}, {`"DE"`, `{"token":123}`}, {`"DE"`, `["a","a"]`}, {`"DE"`, `[null]`}, {`"httpStatus":200`, `"httpStatus":200,"httpStatus":403`}, {`"reason"`, `"status":"pass","reason"`},
		{"region_mismatch", string([]byte{0xff})}, {"region_mismatch", strings.Repeat("a", 65536)},
	} {
		if _, err := wire.DecodeCheckOutput([]byte(strings.Replace(checkOut, x[0], x[1], 1))); err == nil {
			t.Errorf("accepted invalid %q", x[0])
		}
	}
	for _, k := range []string{"observedIp", "point", "runId", "startedAt", "timeout", "version", "expiresAt", "schema"} {
		if _, err := wire.DecodeCheckOutput([]byte(`{"` + k + `":42,` + checkOut[1:])); err == nil {
			t.Errorf("accepted spoofed %s", k)
		}
	}
	if _, err := wire.DecodeCheckOutput([]byte(checkOut + checkOut)); err == nil {
		t.Fatal("accepted two documents")
	}
}

func TestCheckUnknownWithoutValue(t *testing.T) {
	raw := []byte(`{"status":"unknown","value":null,"reason":"captcha","latencyMs":0,"evidence":{}}`)
	if out, err := wire.DecodeCheckOutput(raw); err != nil || out.Status != "unknown" || out.ValueType() != "" {
		t.Fatal("unknown is not a negative")
	}
}

func TestCheckEvidenceCannotImpersonateRunner(t *testing.T) {
	for _, field := range []string{
		"runId", "observedIp", "point", "revision", "nodeId", "addressId", "version", "startedAt", "finishedAt",
		"ttl", "expiresAt", "expectedPublicIp", "sourceIp", "controlOK", "dnsBound", "pathBound", "isolationOK",
		"OBSERVED_IP", "run-id", "expires.at", `\u006fbsErvedIp`,
	} {
		raw := strings.Replace(checkOut, `"httpStatus":200`, `"steps":[{"detail":{"`+field+`":"forged"}}]`, 1)
		if _, err := wire.DecodeCheckOutput([]byte(raw)); err == nil {
			t.Errorf("accepted nested runner field %q", field)
		}
	}
	safe := strings.Replace(checkOut, `"httpStatus":200`, `"steps":[{"label":"observedIp","httpStatus":200}]`, 1)
	if _, err := wire.DecodeCheckOutput([]byte(safe)); err != nil {
		t.Fatal("rejected a string value containing a field name")
	}
}

func TestCheckWireBoundsAndTypes(t *testing.T) {
	for _, tc := range []struct{ name, original, changed string }{
		{"unknown member", `"status"`, `"extra":true,"status"`},
		{"escaped duplicate", `"status"`, `"sta\u0074us":"pass","status"`},
		{"nested duplicate", `"httpStatus":200`, `"m":[{"a":1,"\u0061":2}]`},
		{"number overflow", `"DE"`, "1e5000"},
		{"mixed set", `"DE"`, `["a",true]`},
		{"repeated set", `"DE"`, `["a","\u0061"]`},
		{"fractional latency", "340", "1.5"},
		{"quoted latency", "340", `"340"`},
		{"null status", `"fail"`, "null"},
		{"nonobject evidence", `{"httpStatus":200}`, "[]"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := wire.DecodeCheckOutput([]byte(strings.Replace(checkOut, tc.original, tc.changed, 1))); err == nil {
				t.Fatal("accepted invalid stdout")
			}
		})
	}
	limit := checkOut + strings.Repeat(" ", (64<<10)-len(checkOut))
	if _, err := wire.DecodeCheckOutput([]byte(limit)); err != nil {
		t.Fatal("rejected a valid document exactly at the byte limit")
	}
	if _, err := wire.DecodeCheckOutput([]byte(limit + " ")); err == nil {
		t.Fatal("ignored excessive trailing bytes")
	}
	for _, raw := range []string{checkIn + checkIn, checkIn + "{}", checkIn + strings.Repeat(" ", 64<<10), checkIn[:len(checkIn)-1]} {
		if _, err := wire.DecodeCheckInput([]byte(raw)); err == nil {
			t.Fatal("invalid stdin accepted")
		}
	}
}
