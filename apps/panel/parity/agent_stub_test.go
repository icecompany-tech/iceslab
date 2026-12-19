package parity_test

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"

	fleet "github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/contract"
)

// stubAgent answers as the read pass's stub did (parity/copy/guard.ts:72-103): one
// form of each reply per node, picked by the sha256 of the node's address, so both
// sides read the same answer.
type stubAgent struct{}

func variantOf(address string, n int) int {
	sum := sha256.Sum256([]byte(address))
	return int(sum[0]) % n
}

func connLogForms() []string {
	check := func(source, state, since, err string) string {
		s := `{"source":"` + source + `","state":"` + state + `","since":` + since
		if err != "" {
			s += `,"error":` + err
		}
		return s + "}"
	}
	return []string{
		`{"present":false,"since":null,"sources":[],"checks":[` + check("journal", "clean", "null", "") + `,` + check("syslog", "clean", "null", "") + `]}`,
		`{"present":true,"since":"2026-10-01T03:04:05.678Z","sources":["journal"],"checks":[` + check("journal", "found", `"2026-10-01T03:04:05.678Z"`, "") + `,` + check("syslog", "clean", "null", "") + `]}`,
		`{"present":true,"since":"2026-09-01T00:00:00.000Z","sources":["journal","syslog"],"checks":[` + check("journal", "found", `"2026-10-01T03:04:05.678Z"`, "") + `,` + check("syslog", "found", `"2026-09-01T00:00:00.000Z"`, "") + `]}`,
		`{"present":null,"since":null,"sources":[],"checks":[` + check("journal", "failed", "null", `"journalctl: exit status 1 <&>"`) + `,` + check("syslog", "clean", "null", "") + `]}`,
		`{"present":false,"since":null,"sources":[],"checks":[` + check("journal", "absent", "null", "") + `,` + check("syslog", "absent", "null", "") + `]}`,
	}
}

func (stubAgent) ConnLog(_ context.Context, address string) (json.RawMessage, error) {
	forms := connLogForms()
	switch v := variantOf(address, len(forms)+2); v {
	case len(forms):
		return nil, &fleet.AgentError{Status: 404, Message: "not found"}
	case len(forms) + 1:
		return nil, &fleet.AgentError{Status: 500, Message: "agent said no"}
	default:
		return json.RawMessage(forms[v]), nil
	}
}

func (stubAgent) UfwPorts(_ context.Context, address string) (fleet.UfwPorts, error) {
	forms := []fleet.UfwPorts{
		{Managed: false, Ports: []fleet.UfwPort{}},
		{Managed: true, Ports: []fleet.UfwPort{}},
		{Managed: true, Ports: []fleet.UfwPort{{Port: 22, Proto: "tcp"}, {Port: 443, Proto: "tcp"}, {Port: 443, Proto: "udp"}, {Port: 1337, Proto: "tcp"}, {Port: 51820, Proto: "udp"}, {Port: 9999, Proto: "udp"}}},
	}
	switch v := variantOf(address, len(forms)+2); v {
	case len(forms):
		return fleet.UfwPorts{}, &fleet.AgentError{Status: 404, Message: "not found"}
	case len(forms) + 1:
		return fleet.UfwPorts{}, errors.New("connect ECONNREFUSED")
	default:
		return forms[v], nil
	}
}
