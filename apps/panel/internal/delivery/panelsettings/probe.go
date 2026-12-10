package panelsettings

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/appsettings"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/httpjson"
)

type probeReply struct {
	OK         bool    `json:"ok"`
	Status     int     `json:"status"`
	DurationMs int64   `json:"ms"`
	CertExpiry *string `json:"tlsExpiresAt"`
	CheckedAt  string  `json:"checkedAt"`
	URL        string  `json:"url"`
	Error      string  `json:"error,omitempty"`
}

func RegisterProbe(api huma.API, store *appsettings.Settings, origin, prefix string) {
	client := &http.Client{Timeout: 5 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	huma.Register(api, huma.Operation{OperationID: "probeSubscriptionRoute", Method: http.MethodPost, Path: "/api/settings/subscription/probe", Summary: "Check the configured subscription address"}, func(ctx context.Context, _ *struct{}) (*struct{ Body probeReply }, error) {
		host, err := store.SubscriptionPublicHost(ctx)
		if err != nil {
			return nil, fmt.Errorf("read subscription probe host: %w", err)
		}
		base := origin
		if host != "" {
			base = "https://" + host
		}
		if base == "" {
			return nil, &httpjson.Answer{Status: 503, Body: map[string]any{"error": "PROBE_UNAVAILABLE", "message": "Subscription public URL is not configured"}}
		}
		target := base + prefix + "/probe-" + uuid.NewString()
		return &struct{ Body probeReply }{probeAddress(ctx, client, target)}, nil
	})
}

// The request carries a fresh fictitious token. Only the subscription service's
// own missing-token response confirms that the configured prefix is routed.
func probeAddress(ctx context.Context, client *http.Client, target string) probeReply {
	start := time.Now()
	reply := probeReply{CheckedAt: httpjson.ISO(start), URL: target}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		reply.Error = "Invalid subscription address"
		return reply
	}
	req.Header.Set("User-Agent", "iceslab-panel-probe/1")
	res, err := client.Do(req)
	if err != nil {
		var transport *url.Error
		if errors.As(err, &transport) {
			err = transport.Err
		}
		reply.Error = err.Error()
		reply.DurationMs = time.Since(start).Milliseconds()
		return reply
	}
	defer func() { _ = res.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(res.Body, 4096))
	reply.DurationMs = time.Since(start).Milliseconds()
	if err != nil {
		reply.Error = "Cannot read the subscription response"
		return reply
	}
	reply.Status = res.StatusCode
	if res.TLS != nil && len(res.TLS.PeerCertificates) > 0 {
		stamp := httpjson.ISO(res.TLS.PeerCertificates[0].NotAfter)
		reply.CertExpiry = &stamp
	}
	ct := res.Header.Get("Content-Type")
	var refusal struct{ Error, Message string }
	reply.OK = reply.Status == 404 && strings.Contains(strings.ToLower(ct), "application/json") && json.Unmarshal(body, &refusal) == nil && refusal.Error == "NOT_FOUND" && refusal.Message == "Subscription not found"
	if !reply.OK {
		if ct == "" {
			ct = "no content type"
		}
		reply.Error = fmt.Sprintf("the address answered %d (%s), not the subscription route: the request did not reach the panel backend at this prefix", reply.Status, ct)
	}
	return reply
}
