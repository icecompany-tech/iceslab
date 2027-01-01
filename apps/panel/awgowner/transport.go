package awgowner

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"encoding/json"
	"io"
	"mime"
	"net"
	"net/http"
	"net/netip"
	"strings"
	"time"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/mtls"
)

const (
	ownerRequestTimeout = 65 * time.Second
	ownerResponseLimit  = 64 << 10
)

func validOwnerAddress(address string) bool {
	addr, err := netip.ParseAddrPort(address)
	return err == nil && addr.String() == address && addr.Port() != 0 &&
		addr.Addr().IsLoopback() && !addr.Addr().Is4In6() && addr.Addr().Zone() == ""
}

func newTransport(cfg Config) (*http.Client, error) {
	if !validOwnerAddress(cfg.Address) || cfg.ServerSHA256 == [sha256.Size]byte{} {
		return nil, ErrInvalid
	}
	tlsConfig, err := mtls.Client(cfg.CertFile, cfg.KeyFile, cfg.ServerCAFile)
	if err != nil {
		// Certificate loaders may include paths or material in their errors.
		return nil, ErrInvalid
	}
	tlsConfig.VerifyConnection = func(state tls.ConnectionState) error {
		// TLS still verifies the CA and the numeric IP SAN before running this.
		if len(state.VerifiedChains) == 0 || len(state.PeerCertificates) == 0 ||
			sha256.Sum256(state.PeerCertificates[0].Raw) != cfg.ServerSHA256 {
			return ErrUnavailable
		}
		return nil
	}
	protocols := new(http.Protocols)
	protocols.SetHTTP1(true)
	dialer := &net.Dialer{Timeout: 3 * time.Second}
	return &http.Client{
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, network, address string) (net.Conn, error) {
				if address != cfg.Address {
					return nil, ErrInvalid
				}
				conn, err := dialer.DialContext(ctx, network, address)
				if err != nil {
					return nil, ErrUnavailable
				}
				return conn, nil
			},
			TLSClientConfig:        tlsConfig,
			TLSHandshakeTimeout:    5 * time.Second,
			Protocols:              protocols,
			DisableKeepAlives:      true,
			DisableCompression:     true,
			MaxResponseHeaderBytes: 16 << 10,
		},
		Timeout:       ownerRequestTimeout,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}, nil
}

func post(ctx context.Context, client *http.Client, addr, action string, body any) ([]byte, error) {
	if client == nil || !validOwnerAddress(addr) {
		return nil, ErrInvalid
	}
	wantStatus := http.StatusOK
	switch action {
	case "owner-version", "reserve", "issue", string(RouterPorts):
	case "revoke":
		wantStatus = http.StatusAccepted
	default:
		return nil, ErrInvalid
	}
	raw, err := json.Marshal(body)
	if err != nil {
		return nil, ErrInvalid
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://"+addr+"/v1/awg/"+action, bytes.NewReader(raw))
	if err != nil {
		return nil, ErrInvalid
	}
	// POSTs have no replayable body, including after a failed connection.
	req.GetBody = nil
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return nil, ErrUnavailable
	}
	defer func() { _ = resp.Body.Close() }()

	switch {
	case resp.StatusCode == http.StatusConflict:
		return nil, ErrConflict
	case resp.StatusCode == http.StatusBadRequest || resp.StatusCode == http.StatusForbidden:
		return nil, ErrRejected
	case resp.StatusCode >= 500 && resp.StatusCode <= 599:
		return nil, ErrUnavailable
	case resp.StatusCode != wantStatus || !ownerNoStore(resp.Header.Values("Cache-Control")):
		return nil, ErrResponse
	}

	payload, err := io.ReadAll(io.LimitReader(resp.Body, ownerResponseLimit+1))
	if err != nil {
		return nil, ErrUnavailable
	}
	if len(payload) > ownerResponseLimit {
		return nil, ErrResponse
	}
	if wantStatus == http.StatusAccepted {
		if len(payload) != 0 {
			return nil, ErrResponse
		}
		return nil, nil
	}
	types := resp.Header.Values("Content-Type")
	if len(types) != 1 {
		return nil, ErrResponse
	}
	mediaType, _, err := mime.ParseMediaType(types[0])
	if err != nil || mediaType != "application/json" || !json.Valid(payload) {
		return nil, ErrResponse
	}
	return payload, nil
}

func ownerNoStore(values []string) bool {
	for _, value := range values {
		// Quoted extension arguments can contain commas. Count only a bare
		// directive, outside any quoted argument.
		begin := 0
		quoted, escaped := false, false
		for i := 0; i < len(value); i++ {
			if escaped {
				escaped = false
				continue
			}
			switch value[i] {
			case '\\':
				escaped = quoted
			case '"':
				quoted = !quoted
			case ',':
				if !quoted {
					if strings.EqualFold(strings.TrimSpace(value[begin:i]), "no-store") {
						return true
					}
					begin = i + 1
				}
			}
		}
		if !quoted && strings.EqualFold(strings.TrimSpace(value[begin:]), "no-store") {
			return true
		}
	}
	return false
}
