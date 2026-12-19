package appsettings

import (
	"context"
	"encoding/json"
	"regexp"
	"strconv"
)

var subscriptionHost = regexp.MustCompile(`^(?:[Hh][Tt][Tt][Pp][Ss]?://)?([a-zA-Z0-9.-]+(?::([0-9]{1,5}))?)$`)

// SubscriptionPublicHost follows normalizeSubscriptionPublicHost. A malformed
// saved row falls back to the deployment's configured subscription origin.
func (s *Settings) SubscriptionPublicHost(ctx context.Context) (string, error) {
	raw, err := s.store.value(ctx, "subscriptionPublicHost")
	if err != nil {
		return "", err
	}
	var host string
	if json.Unmarshal(raw, &host) != nil {
		return "", nil
	}
	return NormalizeSubscriptionHost(host), nil
}

func NormalizeSubscriptionHost(host string) string {
	match := subscriptionHost.FindStringSubmatch(host)
	if match == nil {
		return ""
	}
	if match[2] != "" {
		port, _ := strconv.Atoi(match[2])
		if port < 1 || port > 65535 {
			return ""
		}
	}
	return match[1]
}
