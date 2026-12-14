package subpage

import (
	"encoding/base64"
	"encoding/json"
	"net/url"
	"slices"
	"strconv"
	"strings"
)

type appAction struct{ Kind, Scheme string }
type subscriptionApp struct {
	ID, Name, Site        string
	Platforms, Protocols  []string
	Action                appAction
	Recommended, Advanced bool
}
type subscriptionStep struct{ Title, Text string }
type pageLabels struct {
	RouterLabel, ChooseApp, WholeList, AllApps, AllAppsNote, GroupPlain, GroupAdvanced                                string
	ShowAll, Setup, PickPlatformBtn, Telegram, TelegramNote, TelegramShort                                            string
	StepGet, StepAdd, EnterOnTv                                                                                       string
	StepsTv, StepsRouter, StepsGeneric                                                                                []subscriptionStep
	DlGroupClients, DlGroupRouter, DlGroupOther, DlTitle, DlNote, DlHint, DlWarn, DlCopy, DlGet, DlCopyKey            string
	TgOpen, OutlineOpen                                                                                               string
	TgHTTPFields                                                                                                      struct{ Server, Port, Login, Password, CopyPassword string }
	FormatNames, Formats, StatusValues                                                                                map[string]string
	StoppedCard                                                                                                       noticeCard
	DeadLinkNote                                                                                                      string
	Protocols, ProtocolsAll, ProtocolsHint, ProtocolsEmpty, ProtocolsEmptyTitle                                       string
	NoServers, NoServersTitle                                                                                         string
	Unlimited, Traffic, Expires, NoExpiry, DaysLeft, NoteExpiring, NoteTrafficLow, LowTraffic, Expiring               string
	Days                                                                                                              []string
	Transfer, TransferShort, TransferTitle, TransferNote, TransferWarn, Close, Copy, CopyLink, CopyLinkShort, SubLink string
	QrNeedsJs, ScanTitle, CopyKey, Awg3Client, OneTunnel, OneTunnelMany, Support                                      string
}

type subscriptionGlyph struct {
	Box, Attrs, Body string
	Ink              *float64
}
type subscriptionRegistry struct {
	Apps                                  []subscriptionApp
	PlatformGlyph, PlatformLabel, AppMark map[string]string
	PlatformOrder, ProtocolNames          []string
	Glyphs                                map[string]subscriptionGlyph
	FallbackFormats                       map[string][]string
	Labels                                map[string]pageLabels
}

var activeRegistry = func() subscriptionRegistry { //nolint:gochecknoglobals // Parse the embedded, read-only UI catalog once for all requests.
	var data subscriptionRegistry
	if err := json.Unmarshal(registryJSON, &data); err != nil {
		panic(err)
	}
	return data
}()

type iconSheet struct{ keys []string }

func (s *iconSheet) draw(key, cls string) string {
	if !slices.Contains(s.keys, key) {
		s.keys = append(s.keys, key)
	}
	return `<svg class="` + cls + `" aria-hidden="true"><use href="#g-` + key + `"/></svg>`
}
func (s *iconSheet) sprite() string {
	if len(s.keys) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString(`<svg class="sprite" width="0" height="0" aria-hidden="true" focusable="false">`)
	for _, key := range s.keys {
		g := activeRegistry.Glyphs[key]
		b.WriteString(`<symbol id="g-` + key + `" viewBox="` + g.Box + `"`)
		if g.Attrs != "" {
			b.WriteString(" " + g.Attrs)
		}
		b.WriteString(">" + g.Body + "</symbol>")
	}
	b.WriteString("</svg>")
	return b.String()
}

func includeApp(v View, ids ...string) bool {
	return v.AppIDs == nil || slices.ContainsFunc(ids, func(id string) bool {
		return slices.Contains(*v.AppIDs, id)
	})
}

func allowedLink(raw string, schemes ...string) string {
	u, err := url.Parse(raw)
	if err != nil || strings.TrimSpace(raw) != raw || !slices.Contains(schemes, strings.ToLower(u.Scheme)) || u.Host == "" {
		return ""
	}
	return raw
}

func allowedMTProtoLink(raw, scheme string) string {
	link := allowedLink(raw, scheme)
	if link == "" {
		return ""
	}
	u, err := url.Parse(link)
	if err != nil {
		return ""
	}
	if scheme == "tg" && (u.Hostname() != "proxy" || u.Path != "") {
		return ""
	}
	if scheme == "https" && (strings.ToLower(u.Hostname()) != "t.me" || u.Path != "/proxy") {
		return ""
	}
	return link
}

func withPageProtocols(raw string, protocols []string) string {
	rest, fragment, hasFragment := strings.Cut(raw, "#")
	path, query, _ := strings.Cut(rest, "?")
	params := make([]string, 0, len(protocols)+1)
	if len(protocols) > 0 {
		params = append(params, "protocols="+strings.Join(protocols, ","))
	}
	for _, param := range strings.Split(query, "&") {
		if param != "" && !strings.HasPrefix(param, "protocols=") {
			params = append(params, param)
		}
	}
	if len(params) > 0 {
		path += "?" + strings.Join(params, "&")
	}
	if hasFragment {
		path += "#" + fragment
	}
	return path
}

func pageQuery(raw, query string) string {
	if strings.Contains(raw, "?") {
		return raw + "&" + query
	}
	return raw + "?" + query
}

func pageEncodeComponent(raw string) string {
	const hex = "0123456789ABCDEF"
	var b strings.Builder
	for i := 0; i < len(raw); i++ {
		c := raw[i]
		if c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || strings.ContainsRune("-_.!~*'()", rune(c)) {
			b.WriteByte(c)
		} else {
			b.WriteByte('%')
			b.WriteByte(hex[c>>4])
			b.WriteByte(hex[c&15])
		}
	}
	return b.String()
}

func appAddURL(action appAction, raw string) (string, string) {
	switch action.Kind {
	case "deeplink":
		switch action.Scheme {
		case "hiddify", "streisand", "v2raytun":
			return action.Scheme + "://import/" + raw, "ExternalLink"
		case "happ":
			return "happ://add/" + raw, "ExternalLink"
		case "v2rayng":
			return "v2rayng://install-sub?url=" + pageEncodeComponent(raw), "ExternalLink"
		case "clash":
			return "clash://install-config?url=" + pageEncodeComponent(raw), "ExternalLink"
		case "singbox":
			return "sing-box://import-remote-profile?url=" + pageEncodeComponent(raw), "ExternalLink"
		case "shadowrocket":
			return "sub://" + base64.StdEncoding.EncodeToString([]byte(raw)), "ExternalLink"
		}
	case "awg-vpn", "awg-conf":
		return "#scan", "qr"
	case "download":
		return "#downloads", "DownloadIcon"
	case "outline":
		return "#downloads", "ExternalLink"
	}
	return "#sublink", "copy"
}

func pageAttribute(name, value string) string {
	return " " + name + "=\"" + escape(value) + "\""
}

func renderAppCard(a subscriptionApp, raw string, icons *iconSheet, on bool) string {
	href, glyph := appAddURL(a.Action, raw)
	class := "app-card"
	if on {
		class += " is-on"
	}
	attributes := pageAttribute("class", class) + pageAttribute("data-app", a.Name) +
		pageAttribute("data-app-add", href) + pageAttribute("data-app-kind", a.Action.Kind)
	if a.Site != "" {
		attributes += pageAttribute("data-app-site", a.Site)
	}
	markKey := activeRegistry.AppMark[a.Name]
	var artwork string
	if markKey == "" {
		artwork = `<span class="app-card__glyph">` + icons.draw(glyph, "ic") + "</span>"
	} else {
		g := activeRegistry.Glyphs[markKey]
		if g.Ink != nil {
			attributes += pageAttribute("style", "--mark-o:"+strconv.FormatFloat(*g.Ink, 'f', -1, 64))
		}
		artwork = `<span class="app-card__mark">` + icons.draw(markKey, "mrk-big") + "</span>"
	}
	dot := ""
	if a.Recommended {
		dot = `<span class="app-card__dot"></span>`
	}
	return `<button type="button"` + attributes + `>` + dot + `<span class="app-card__name">` + escape(a.Name) + "</span>" + artwork + "</button>"
}
