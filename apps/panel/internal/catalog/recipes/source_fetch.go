package recipes

import (
	"context"
	"fmt"
	"net"
	"net/url"
	"strings"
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
		if !publicSourceIP(ip) {
			return fmt.Errorf("source URL resolves to a private address")
		}
		return nil
	}
	addrs, err := net.DefaultResolver.LookupIP(ctx, "ip", host)
	if err != nil || len(addrs) == 0 {
		return fmt.Errorf("source URL host cannot be resolved")
	}
	for _, ip := range addrs {
		if !publicSourceIP(ip) {
			return fmt.Errorf("source URL resolves to a private address")
		}
	}
	return nil
}
