// Package appsettings reads the panel's settings rows (app_settings), as
// settings.service.ts parses them: a row that does not parse falls back, a hand
// edit never breaks a read.
package appsettings

import (
	"context"
	"encoding/json"
	"slices"
)

// BuiltInPresets are ROUTING_PRESET_IDS (packages/shared/src/routing.ts:20).
func BuiltInPresets() []string { return []string{"proxy-all", "ru-split", "cn-split"} }

// Settings reads the rows.
type Settings struct{ store *store }

// RoutingPreset is the panel-wide routing preset: a built-in key, proxy-all when
// the row is missing or names none (settings.service.ts, subscriptionRoutingPreset).
func (s *Settings) RoutingPreset(ctx context.Context) (string, error) {
	raw, err := s.store.value(ctx, "subscriptionRoutingPreset")
	if err != nil {
		return "", err
	}
	var v any
	_ = json.Unmarshal(raw, &v) // a value that does not parse names no preset
	if p, ok := v.(string); ok && slices.Contains(BuiltInPresets(), p) {
		return p, nil
	}
	return "proxy-all", nil
}
