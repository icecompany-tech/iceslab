package snapshot

import (
	"encoding/json"
	"math"
	"unicode/utf16"
)

// PublicSettings is the bounded public subscription metadata in a v1 catalog.
// A nil DirectSettings.Public identifies catalogs from older publishers.
type PublicSettings struct {
	ProfileTitle        *string `json:"profileTitle,omitempty"`
	BrandName           string  `json:"brandName,omitempty"`
	SupportURL          string  `json:"supportUrl,omitempty"`
	AnnounceTemplate    string  `json:"announceTemplate,omitempty"`
	UpdateIntervalHours int     `json:"updateIntervalHours,omitempty"`
}

func publicSettings(raw []byte) *PublicSettings {
	settings := &PublicSettings{UpdateIntervalHours: 24}
	var fields map[string]json.RawMessage
	if json.Unmarshal(raw, &fields) != nil {
		return settings
	}
	var hours float64
	if json.Unmarshal(fields["subscriptionUpdateIntervalHours"], &hours) == nil {
		hours = math.Trunc(hours)
		if hours >= 1 && hours <= 168 {
			settings.UpdateIntervalHours = int(hours)
		}
	}
	if title := publicText(fields["subscriptionProfileTitle"], 128); title != "" {
		settings.ProfileTitle = &title
	}
	settings.BrandName = publicText(fields["brandName"], 64)
	// The public renderer applies the same WHATWG header URL normalization
	// to operator settings and legacy Unicode URLs.
	settings.SupportURL = publicText(fields["subscriptionSupportUrl"], 255)
	settings.AnnounceTemplate = publicText(fields["subscriptionAnnounceTemplate"], 512)
	return settings
}

func publicText(raw json.RawMessage, maxUnits int) string {
	var value string
	if json.Unmarshal(raw, &value) != nil {
		return ""
	}
	units := 0
	for _, r := range value {
		units += utf16.RuneLen(r)
		if units > maxUnits {
			return ""
		}
	}
	return value
}
