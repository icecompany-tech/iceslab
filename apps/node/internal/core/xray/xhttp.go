package xray

import (
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
)

const (
	xhttpUserTimeout       = 120000
	xhttpKeepAliveIdle     = 120
	xhttpKeepAliveInterval = 30
)

// Xray's TransportProtocol.Build accepts both spellings, ignoring case.
func isXHTTP(network string) bool {
	return strings.EqualFold(network, "xhttp") || strings.EqualFold(network, "splithttp")
}

// validateXHTTPSockopt checks the complete server JSON, including cascade
// fragments that bypass InboundConfig. All publications, including Start after
// a core replacement and live user updates, pass through renderMultiConfigInto.
// The core itself can accept missing options. Never echo credentials or tags.
func validateXHTTPSockopt(blob []byte) error {
	var doc struct {
		Inbounds []struct {
			Stream struct {
				Network string
				Sockopt json.RawMessage
			} `json:"streamSettings"`
		}
	}
	if err := json.Unmarshal(blob, &doc); err != nil {
		return errors.New("cannot read Xray inbound stream settings")
	}
	for i, in := range doc.Inbounds {
		if !isXHTTP(in.Stream.Network) {
			continue
		}
		var options map[string]json.RawMessage
		if err := json.Unmarshal(in.Stream.Sockopt, &options); err != nil {
			return fmt.Errorf("XHTTP inbounds[%d].streamSettings.sockopt.tcpUserTimeout missing or invalid", i)
		}
		for _, field := range []struct {
			name string
			want int
		}{
			{"tcpUserTimeout", xhttpUserTimeout},
			{"tcpKeepAliveIdle", xhttpKeepAliveIdle},
			{"tcpKeepAliveInterval", xhttpKeepAliveInterval},
		} {
			if string(options[field.name]) != strconv.Itoa(field.want) {
				return fmt.Errorf("XHTTP inbounds[%d].streamSettings.sockopt.%s must be %d", i, field.name, field.want)
			}
		}
	}
	return nil
}
