package subpage

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
)

var downloadFits = map[string]string{ //nolint:gochecknoglobals // This read-only format-to-platform table is shared with all rendered pages.
	"plain":    "windows ios android macos linux androidtv appletv router",
	"clash":    "windows ios android macos linux",
	"singbox":  "windows ios android macos linux androidtv appletv",
	"xrayjson": "windows ios android macos linux",
	"surge":    "ios macos", "quantumultx": "ios", "loon": "ios",
	"outline": "ios android windows macos linux", "xkeen": "router", "wgconf": "router",
}

type subscriptionDownload struct{ format, label, node string }

func downloadRowHead(format, node, fits string, warn bool, t pageLabels) string {
	name := t.FormatNames[format]
	if name == "" {
		name = format
	}
	if node != "" {
		name += " · " + node
	}
	note := "dl-row__note"
	if warn {
		note += " dl-row__note--warn"
	}
	return `<div class="dl-row"` + pageAttribute("data-dl-fits", fits) +
		`><div class="dl-row__col"><div class="dl-row__name"><span class="dl-row__dot" aria-hidden="true"></span>` +
		escape(name) + "</div><div" + pageAttribute("class", note) + ">" + escape(t.Formats[format]) + "</div>"
}

func downloadLinkRow(format, node, link, copyLabel, openLabel string, t pageLabels, icons *iconSheet) string {
	return downloadLinkRowWithLinks(format, node, link, link, copyLabel, openLabel, t, icons)
}

func downloadLinkRowWithLinks(format, node, copyLink, openLink, copyLabel, openLabel string, t pageLabels, icons *iconSheet) string {
	if copyLink == "" || openLink == "" {
		return ""
	}
	return downloadRowHead(format, node, downloadFits[format], true, t) +
		`</div><div class="dl-row__actions"><button class="dl-btn dl-btn--ghost" type="button"` +
		pageAttribute("data-copy-text", copyLink) + ">" + icons.draw("copy", "ic") + "<span>" + escape(copyLabel) +
		`</span></button><a class="dl-btn"` + pageAttribute("href", openLink) + ">" + icons.draw("ExternalLink", "ic") +
		"<span>" + escape(openLabel) + "</span></a></div></div>"
}

func telegramDownloads(v View, t pageLabels, icons *iconSheet) string {
	var b strings.Builder
	for _, n := range v.MTProtoNodes {
		copyLink := allowedMTProtoLink(n.TmeURI, "https")
		openLink := allowedMTProtoLink(n.URI, "tg")
		if openLink == "" {
			openLink = copyLink
		}
		if copyLink == "" {
			copyLink = openLink
		}
		b.WriteString(downloadLinkRowWithLinks("mtproto", n.NodeName, copyLink, openLink, t.DlCopy, t.TgOpen, t, icons))
	}
	for _, n := range v.TelegramProxies {
		key := "tg-http"
		if n.Kind == "socks" {
			key = "tg-socks"
			if link := allowedLink(n.TgURI, "tg", "https", "http"); link != "" {
				b.WriteString(downloadLinkRow(key, n.NodeName, link, t.DlCopy, t.TgOpen, t, icons))
				continue
			}
		}
		b.WriteString(downloadRowHead(key, n.NodeName, "", true, t))
		f := t.TgHTTPFields
		field := func(label, value string) string {
			return `<button class="dl-row__field" type="button" aria-label="` + escape(t.Copy+": "+label) + `"` +
				pageAttribute("data-copy-text", value) + "><span>" + escape(label) + "</span> <code>" + escape(value) + `</code></button> `
		}
		b.WriteString(`<div class="dl-row__note">` + field(f.Server, n.Host) + field(f.Port, strconv.Itoa(n.Port)) +
			field(f.Login, n.Username) + field(f.Password, n.Password) +
			`</div></div></div>`)
	}
	return b.String()
}

func renderDownloads(v View, t pageLabels, icons *iconSheet) string {
	if v.AppIDs != nil && len(*v.AppIDs) == 0 {
		return ""
	}
	carries := func(format string) bool {
		if v.CarriedFormats != nil {
			return slices.Contains(v.CarriedFormats, format)
		}
		return slices.ContainsFunc(v.Protocols, func(p string) bool {
			return slices.Contains(activeRegistry.FallbackFormats[p], format)
		})
	}
	var clients, router, other []subscriptionDownload
	for _, format := range []string{"clash", "singbox", "xrayjson", "xrayjson-array", "surge", "quantumultx", "loon", "json"} {
		if carries(format) {
			clients = append(clients, subscriptionDownload{format: format})
		}
	}
	if carries("xkeen") {
		router = append(router, subscriptionDownload{format: "xkeen"})
	}
	for _, n := range v.AWGNodes {
		if includeApp(v, "amneziawg", "wgQuick", "keenetic", "openwrt") {
			router = append(router, subscriptionDownload{"wgconf", n.NodeName, awgNodeID(n)})
		}
		if includeApp(v, "amneziavpn") {
			other = append(other, subscriptionDownload{"amneziavpn", n.NodeName, awgNodeID(n)})
		}
	}
	other = append(other, subscriptionDownload{format: "plain"})
	telegram := telegramDownloads(v, t, icons)
	var outline strings.Builder
	if includeApp(v, "outline") {
		for _, n := range v.OutlineNodes {
			outline.WriteString(downloadLinkRow("outline", n.NodeName, allowedLink(n.Key, "ssconf"), t.DlCopyKey, t.OutlineOpen, t, icons))
		}
	}
	row := func(d subscriptionDownload) string {
		href := pageQuery(v.SubURL, "format="+d.format)
		if d.node != "" {
			href += "&node=" + pageEncodeComponent(d.node)
		}
		class := "dl-btn"
		if d.format != "plain" {
			class += " dl-btn--ghost"
		}
		html := downloadRowHead(d.format, d.label, downloadFits[d.format], d.label != "", t) +
			`</div><div class="dl-row__actions"><button` + pageAttribute("class", class) + ` type="button"` +
			pageAttribute("data-copy-config", href) + ">" + icons.draw("copy", "ic") +
			"<span>" + escape(t.DlCopy) + "</span></button>"
		if d.format != "plain" {
			html += `<a class="dl-btn"` + pageAttribute("href", href+"&dl=1") + ">" + icons.draw("DownloadIcon", "ic") +
				"<span>" + escape(t.DlGet) + "</span></a>"
		}
		return html + "</div></div>"
	}
	group := func(id, title string, rows []subscriptionDownload, extras string) string {
		if len(rows) == 0 && extras == "" {
			return ""
		}
		var b strings.Builder
		b.WriteString(`<div class="dl-group"` + pageAttribute("data-dl-group", id) +
			`><div class="all-apps__group-title">` + escape(title) + "</div>" + extras)
		for _, item := range rows {
			b.WriteString(row(item))
		}
		return b.String() + "</div>"
	}
	body := group("clients", t.DlGroupClients, clients, "") + group("router", t.DlGroupRouter, router, "") +
		group("other", t.DlGroupOther, other, outline.String())
	tools := ""
	if telegram != "" {
		tools = `<details class="telegram-tools"><summary>` + icons.draw("Telegram", "ic") + "<span>Telegram<small>" +
			escape(t.TelegramShort) + "</small></span></summary>" + telegram + "</details>"
	}
	count := len(clients) + len(router) + len(other) + len(v.OutlineNodes)
	return tools + fmt.Sprintf(`<div class="dl-card" id="downloads">
    <div class="all-apps all-apps--flat" data-all-apps>
      <div class="all-apps__top">
        <div class="all-apps__line">
          %s
          <span class="all-apps__title">%s</span>
          <span class="all-apps__count">%d</span>
          <button class="all-apps__toggle" type="button" data-toggle-all aria-expanded="false">
            <span>%s</span>%s
          </button>
        </div>
        <div class="all-apps__note dl-note--shut">%s</div>
        <div class="all-apps__note dl-note--open">%s</div>
      </div>
      <div class="all-apps__body">
        %s
        <div class="dl-groups">%s</div>
        <div class="modal__warn dl-warn">%s<span>%s</span></div>
      </div>
    </div>
  </div>`, icons.draw("DownloadIcon", "ic dl-mark"), escape(t.DlTitle), count, escape(t.ShowAll), icons.draw("chevron", "ic ic--sel"),
		escape(t.DlNote), escape(t.DlHint), "", body, icons.draw("alert", "ic"), escape(t.DlWarn))
}
