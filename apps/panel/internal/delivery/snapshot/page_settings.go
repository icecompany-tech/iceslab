package snapshot

import (
	"encoding/json"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"
)

// PageSettings holds the shared public page configuration. Page nil means the
// snapshot predates this projection. AppIDs nil uses the application defaults;
// a present empty list means the operator selected none.
type PageSettings struct {
	DefaultLocale string         `json:"defaultLocale,omitempty"`
	PageLocale    string         `json:"pageLocale,omitempty"`
	PublicHost    string         `json:"publicHost,omitempty"`
	AppIDs        *[]string      `json:"appIds,omitempty"`
	DeadTexts     *PageDeadTexts `json:"deadTexts,omitempty"`
}

type PageDeadTexts struct {
	Expired  *PageLocalizedText `json:"expired,omitempty"`
	Limited  *PageLocalizedText `json:"limited,omitempty"`
	Disabled *PageLocalizedText `json:"disabled,omitempty"`
}

type PageLocalizedText struct {
	RU string `json:"ru,omitempty"`
	EN string `json:"en,omitempty"`
}

// Exact IDs admitted by Fastify's PAGE_APP_OPTIONS. The selectable page
// applications are a subset of the shared client catalog.
// PageAppIDs returns the allowed values for a subscription page app selection.
func PageAppIDs() []string {
	return []string{"happ", "v2raytun", "hiddify", "singbox", "karing", "streisand", "shadowrocket", "v2rayng", "nekobox", "v2rayn", "throne", "clashVerge", "flclash", "incy", "amneziavpn", "amneziawg", "wgQuick", "keenetic", "openwrt", "xkeen", "outline"}
}

func pageSettings(raw []byte) *PageSettings {
	var fields map[string]json.RawMessage
	if json.Unmarshal(raw, &fields) != nil {
		return &PageSettings{}
	}
	return &PageSettings{
		DefaultLocale: pageLocale(fields["defaultLocale"]),
		PageLocale:    pageLocale(fields["subscriptionPageLocale"]),
		PublicHost:    pagePublicHost(publicText(fields["subscriptionPublicHost"], 253)),
		AppIDs:        pageApps(fields["subscriptionPageApps"]),
		DeadTexts:     pageDeadTexts(fields["subscriptionDeadTexts"]),
	}
}

func pageLocale(raw json.RawMessage) string {
	switch v := publicText(raw, 2); v {
	case "ru", "en":
		return v
	}
	return ""
}

var pageHostPattern = regexp.MustCompile(`^(?:[Hh][Tt][Tt][Pp][Ss]?://)?([a-zA-Z0-9.-]+(?::([0-9]{1,5}))?)$`)

func pagePublicHost(raw string) string {
	match := pageHostPattern.FindStringSubmatch(raw)
	if match == nil {
		return ""
	}
	if match[2] != "" {
		port, err := strconv.Atoi(match[2])
		if err != nil || port < 1 || port > 65535 {
			return ""
		}
	}
	return match[1]
}

func pageApps(raw json.RawMessage) *[]string {
	allowed := PageAppIDs()
	var ids []string
	if json.Unmarshal(raw, &ids) != nil || ids == nil || len(ids) > len(allowed) {
		return nil
	}
	for _, id := range ids {
		if !slices.Contains(allowed, id) {
			return nil
		}
	}
	return &ids
}

func pageDeadTexts(raw json.RawMessage) *PageDeadTexts {
	var fields map[string]json.RawMessage
	if json.Unmarshal(raw, &fields) != nil {
		return nil
	}
	texts := PageDeadTexts{
		Expired:  pageLocalizedText(fields["expired"]),
		Limited:  pageLocalizedText(fields["limited"]),
		Disabled: pageLocalizedText(fields["disabled"]),
	}
	if texts.Expired == nil && texts.Limited == nil && texts.Disabled == nil {
		return nil
	}
	return &texts
}

func pageLocalizedText(raw json.RawMessage) *PageLocalizedText {
	var fields map[string]json.RawMessage
	if json.Unmarshal(raw, &fields) != nil {
		return nil
	}
	text := PageLocalizedText{RU: pageDeadText(fields["ru"]), EN: pageDeadText(fields["en"])}
	if text.RU == "" && text.EN == "" {
		return nil
	}
	return &text
}

func pageDeadText(raw json.RawMessage) string {
	value := publicText(raw, 400)
	if strings.TrimFunc(value, func(r rune) bool {
		return (r >= 9 && r <= 13) || r == 0xfeff || r == 0x2028 || r == 0x2029 || unicode.Is(unicode.Zs, r)
	}) == "" {
		return ""
	}
	return value
}
