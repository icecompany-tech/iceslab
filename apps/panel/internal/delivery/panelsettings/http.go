// Package panelsettings serves the operator's subscription delivery settings.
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
	"github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/subpage"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/appsettings"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/httpjson"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/contract"
)

func editableKeys() []string {
	return strings.Fields("brandName subscriptionProfileTitle subscriptionUpdateIntervalHours subscriptionSupportUrl subscriptionAnnounceTemplate subscriptionRoutingPreset subscriptionEntryPoolSize subscriptionTlsFragment subscriptionCustomRoutingRules subscriptionCustomDomainLists defaultLocale subscriptionPageLocale subscriptionPageApps subscriptionDefaultFormat subscriptionLinkShape subscriptionDeadTexts subscriptionPublicHost")
}

type operatorSettings struct{ Body map[string]any }

func RegisterRead(api huma.API, store *appsettings.Settings, subscribers *contract.People, prefix string) {
	huma.Register(api, huma.Operation{OperationID: "getOperatorSettings", Method: http.MethodGet, Path: "/api/settings", Summary: "Read operator settings"}, func(ctx context.Context, _ *struct{}) (*operatorSettings, error) {
		rows, err := store.AllValues(ctx)
		if err != nil {
			return nil, fmt.Errorf("read operator settings: %w", err)
		}
		count, err := subscribers.ActiveSubscriptions(ctx)
		if err != nil {
			return nil, fmt.Errorf("read active subscriptions: %w", err)
		}
		values := make(map[string]any, len(rows)+4)
		for _, key := range editableKeys() {
			values[key] = nil
		}
		for key, raw := range rows {
			values[key] = json.RawMessage(raw)
		}
		values["subscriptionPageAppOptions"] = subpage.AppOptions()
		values["subscriptionPathPrefix"] = prefix
		values["subscriptionPathPrefixSource"] = "env"
		values["subscriptionActiveCount"] = count
		return &operatorSettings{Body: values}, nil
	})
}

func RegisterEdit(api huma.API, save func(context.Context, []appsettings.Edit) error) {
	huma.Register(api, huma.Operation{OperationID: "updatePanelSettings", Method: http.MethodPut, Path: "/api/settings", Summary: "Save operator settings"}, func(ctx context.Context, _ *struct{}) (*struct{ Body updateSettingsReply }, error) {
		body, ok := httpjson.ParsedBody(ctx)
		if !ok {
			return nil, fmt.Errorf("missing settings request parser")
		}
		edits, err := parseEdits(body)
		if err != nil {
			return nil, err
		}
		if err := save(ctx, edits); err != nil {
			return nil, fmt.Errorf("persist settings: %w", err)
		}
		keys := make([]string, len(edits))
		for i, e := range edits {
			keys[i] = e.Key
		}
		return &struct{ Body updateSettingsReply }{updateSettingsReply{true, keys}}, nil
	})
}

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
