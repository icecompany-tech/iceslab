package recipes

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const maxRecipeSourceBytes int64 = 2 << 20

// RegistryRecipe is the schema-v2 JSON object retained until the registry
// merger projects it into the public DTO.
type RegistryRecipe map[string]any

func validateRecipeSourceURL(raw string) (*url.URL, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil {
		return nil, fmt.Errorf("source URL must be a public HTTPS URL")
	}
	return u, nil
}

func publicSourceIP(ip net.IP) bool {
	return ip != nil && !ip.IsLoopback() && !ip.IsPrivate() && !ip.IsLinkLocalUnicast() && !ip.IsUnspecified() && !ip.IsLinkLocalMulticast()
}

func validateSourceHost(ctx context.Context, host string) error {
	if ip := net.ParseIP(host); ip != nil {
		if !publicSourceIP(ip) { return fmt.Errorf("source URL resolves to a private address") }
		return nil
	}
	addrs, err := net.DefaultResolver.LookupIP(ctx, "ip", host)
	if err != nil || len(addrs) == 0 { return fmt.Errorf("source URL host cannot be resolved") }
	for _, ip := range addrs { if !publicSourceIP(ip) { return fmt.Errorf("source URL resolves to a private address") } }
	return nil
}

func fetchRecipeSource(ctx context.Context, raw string) ([]RegistryRecipe, error) {
	initial, err := validateRecipeSourceURL(raw)
	if err != nil { return nil, err }
	client := &http.Client{Timeout: 15 * time.Second, CheckRedirect: func(req *http.Request, via []*http.Request) error {
		if len(via) >= 3 { return http.ErrUseLastResponse }
		u, e := validateRecipeSourceURL(req.URL.String()); if e != nil { return e }
		if e = validateSourceHost(req.Context(), u.Hostname()); e != nil { return e }
		return nil
	}}
	if err := validateSourceHost(ctx, initial.Hostname()); err != nil { return nil, err }
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, initial.String(), nil)
	if err != nil { return nil, fmt.Errorf("build source request: %w", err) }
	resp, err := client.Do(req)
	if err != nil { return nil, fmt.Errorf("fetch recipe source: %w", err) }
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 { return nil, fmt.Errorf("recipe source returned HTTP %d", resp.StatusCode) }
	b, err := io.ReadAll(io.LimitReader(resp.Body, maxRecipeSourceBytes+1))
	if err != nil { return nil, fmt.Errorf("read recipe source: %w", err) }
	if int64(len(b)) > maxRecipeSourceBytes { return nil, fmt.Errorf("recipe source exceeds %d bytes", maxRecipeSourceBytes) }
	var recipes []RegistryRecipe
	if err := json.Unmarshal(b, &recipes); err != nil {
		var envelope struct{ Recipes []RegistryRecipe `json:"recipes"` }
		if e := json.Unmarshal(b, &envelope); e != nil { return nil, fmt.Errorf("decode recipe source: %w", err) }
		recipes = envelope.Recipes
	}
	return recipes, nil
}
