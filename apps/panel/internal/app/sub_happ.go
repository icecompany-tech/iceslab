package app

import (
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

// These URLs carry a subscriber credential. Derive the authority only from
// preconfigured destinations, never Host, Forwarded or a client parameter.
var happAgent = regexp.MustCompile(`(?i)^Happ/[0-9][a-z0-9._-]*(?:[ (]|$)`)
var happToken = regexp.MustCompile(`^[a-zA-Z0-9_-]{8,128}$`)

// Called only on a rendered file, after access and device checks. The page
// comes from that subscription's pinned snapshot, including during reloads.
func (h subscriptionHTTP) setHappMigration(header http.Header, r *http.Request, host, token string, client *string) {
	primary, backup, provider := h.migration.Destinations(host)
	if primary == "" || r.Method != http.MethodGet || !happAgent.MatchString(r.UserAgent()) || !happToken.MatchString(token) {
		return
	}
	// Preserve supported subscription selectors. Never echo arbitrary query
	// fields, ambiguous encodings or a second format on a slug URL.
	values, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		return
	}
	for k, v := range values {
		if len(v) != 1 || !utf8.ValidString(v[0]) || strings.IndexFunc(v[0], unicode.IsControl) >= 0 {
			return
		}
		switch k {
		case "format":
			if client != nil {
				return
			}
		case "protocols", "bundle", "topN", "routing", "template", "fragment", "node", "lang", "dl":
		default:
			return
		}
	}
	prefix := h.prefix
	if prefix == "" {
		prefix = "/sub"
	}
	path := prefix + "/" + token
	if client != nil {
		path += "/" + url.PathEscape(*client)
	}
	if query := values.Encode(); query != "" {
		path += "?" + query
	}
	header.Set("Cache-Control", "private, no-store")
	header.Set("Providerid", provider)
	header.Set("New-Url", primary+path)
	header.Set("Fallback-Url", backup+path)
}
