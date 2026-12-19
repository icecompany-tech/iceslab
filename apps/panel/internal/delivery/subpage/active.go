package subpage

import (
	"errors"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"
)

// The shared collapsed-state selector is more specific than its no-JS
// fallback. Download anchors must remain visible when the toggle cannot run.
const noScriptDownloadsCSS = "\n.nojs #downloads .all-apps__body{display:flex}\n"

func pluralDays(n int, forms []string) string {
	abs := int(math.Abs(float64(n))) % 100
	switch last := abs % 10; {
	case abs > 10 && abs < 20:
		return forms[2]
	case last > 1 && last < 5:
		return forms[1]
	case last == 1:
		return forms[0]
	default:
		return forms[2]
	}
}

func renderActiveUsage(v View, t pageLabels, icons *iconSheet) string {
	u := v.User
	used := max(0, u.TrafficUsedBytes)
	limit := int64(0)
	if u.TrafficLimitBytes != nil {
		limit = *u.TrafficLimitBytes
	}
	trafficLimit, expires, memo := t.Unlimited, t.NoExpiry, ""
	soon := false
	days := ""
	if u.ExpireAt != nil {
		now := v.Now
		if now.IsZero() {
			now = time.Now()
		}
		left := int(math.Ceil(float64(u.ExpireAt.UnixMilli()-now.UnixMilli()) / 86_400_000))
		soon = left <= 7
		days = strconv.Itoa(left) + " " + pluralDays(left, t.Days)
		memo = ` <small class="active-date">` + escape(strings.Replace(t.DaysLeft, "{n}", days, 1)) + "</small>"
		expires = formatDate(u.ExpireAt, v.Lang, false)
	}

	badge := t.StatusValues["active"]
	class, warning := "", ""
	lowTraffic := limit > 0 && float64(limit)-float64(u.TrafficUsedBytes) <= float64(limit)*0.05 && !soon
	if soon {
		badge = t.Expiring
		warning = strings.Replace(t.NoteExpiring, "{n}", days, 1)
	} else if lowTraffic {
		badge = t.LowTraffic
		warning = strings.Replace(t.NoteTrafficLow, "{left}", formatBytes(max(0, limit-used)), 1)
		warning = strings.Replace(warning, "{total}", formatBytes(limit), 1)
	}
	if soon || lowTraffic {
		class = " sub-card__note--warn"
		warning = `<p class="active-warning">` + escape(warning) + "</p>"
	}
	progress := ""
	if limit > 0 {
		trafficLimit = formatBytes(limit)
		warn := ""
		if lowTraffic {
			warn = ` class="low"`
		}
		progress = fmt.Sprintf(`<progress aria-label="%s" max="%d" value="%d"%s></progress>`, escape(t.Traffic), limit, min(used, limit), warn)
	}
	return fmt.Sprintf(`<section class="card sub-card">
    <div class="stopped-row"><strong class="stopped-name">%s</strong>
      <span class="active-badge%s">%s</span>
    </div>
    <div class="active-usage"><div class="stopped-row"><span>%s</span><b>%s</b></div>
      %s
    </div>
    <div class="stopped-row"><span>%s</span><b>%s%s</b></div>
    %s
    <div class="head__actions">
      <button class="hbtn hbtn--qr" type="button" data-open-transfer>
        %s<span class="hbtn__full">%s</span><span class="hbtn__short">%s</span>
      </button>
      <button class="hbtn hbtn--copy" type="button" id="copy">
        %s<span class="hbtn__full">%s</span><span class="hbtn__short">%s</span>
      </button>
    </div>

  </section>`, escape(u.Username), class, escape(badge), escape(t.Traffic), escape(formatBytes(used)+" / "+trafficLimit),
		progress, escape(t.Expires), escape(expires), memo, warning, icons.draw("qr", "ic"), escape(t.Transfer),
		escape(t.TransferShort), icons.draw("copy", "ic"), escape(t.CopyLink), escape(t.CopyLinkShort))
}

func renderInstall(v View, t pageLabels, icons *iconSheet, picker, panels, downloads string) string {
	if panels == "" && downloads == "" && len(v.Protocols) > 0 {
		return ""
	}
	note := ""
	if len(v.Protocols) == 0 {
		if ps := v.ProtocolSwitch; ps != nil && len(ps.Selected) > 0 {
			note = fmt.Sprintf(`<div class="note-strip" data-proto-empty>
      %s
      <div class="note-strip__text"><b class="note-strip__title">%s</b>%s</div>
    </div>`, icons.draw("AlertCircle", "ic"), escape(t.ProtocolsEmptyTitle),
				escape(strings.Replace(t.ProtocolsEmpty, "__PROTOCOLS__", strings.Join(ps.Selected, ", "), 1)))
		} else {
			note = fmt.Sprintf(`<div class="note-strip">
      %s
      <div class="note-strip__text"><b class="note-strip__title">%s</b>%s</div>
    </div>`, icons.draw("AlertCircle", "ic"), escape(t.NoServersTitle), escape(t.NoServers))
		}
	}
	return fmt.Sprintf(`<section class="card install">
    <div class="install__head">
      <h1 class="install__title">%s</h1>
      %s
    </div>
    %s
    %s
  </section>`, escape(t.Setup), picker, note, panels)
}

func activeProtocolChips(v View, t pageLabels) string {
	var chips strings.Builder
	ps := v.ProtocolSwitch
	switchable := ps != nil && (len(ps.Available) > 1 || len(ps.Selected) > 0)
	attribute, hint := "", ""
	if switchable {
		chip := func(protocol, label string, on bool) string {
			class, href := "proto proto--pick", "?"
			if on {
				class += " is-on"
			}
			if protocol != "" {
				href = withPageProtocols("?", []string{protocol})
			}
			return "<a" + pageAttribute("class", class) + pageAttribute("href", href) +
				pageAttribute("data-proto", protocol) + pageAttribute("aria-pressed", strconv.FormatBool(on)) + ">" + escape(label) + "</a>"
		}
		chips.WriteString(chip("", t.ProtocolsAll, len(ps.Selected) == 0))
		for _, p := range ps.Available {
			chips.WriteString(chip(p, p, slices.Contains(ps.Selected, p)))
		}
		attribute, hint = " data-proto-switch", `<div class="protos__hint">`+escape(t.ProtocolsHint)+"</div>"
	} else {
		for _, p := range v.Protocols {
			chips.WriteString(`<span class="proto">` + escape(p) + "</span>")
		}
	}
	if chips.Len() == 0 {
		return ""
	}
	return "<div" + attribute + `><div class="lbl" style="margin-bottom:8px">` + escape(t.Protocols) +
		`</div><div class="protos">` + chips.String() + "</div>" + hint + "</div>"
}

// Active builds the self-contained HTML for a current subscription, including one
// with no available endpoints. All personalized data stays in this response.
func Active(v View) (string, error) {
	if v.User.Status != "active" {
		return "", errors.New("active subscription page requires an active subscription")
	}
	if v.Lang != "ru" {
		v.Lang = "en"
	}
	if allowedLink(v.SubURL, "https", "http") == "" {
		return "", errors.New("invalid subscription URL")
	}
	t := activeRegistry.Labels[v.Lang]
	var icons iconSheet
	picker, panels := renderPlatforms(v, t, &icons)
	downloads := renderDownloads(v, t, &icons)
	scan, err := renderScan(v, t, &icons)
	if err != nil {
		return "", err
	}
	transfer := renderTransfer(v, t, &icons)
	support := ""
	if link := allowedLink(v.SupportURL, "https", "http", "tg"); link != "" {
		support = `<a class="support"` + pageAttribute("href", link) + ` rel="noopener noreferrer">` + escape(t.Support) + " -&gt;</a>"
	}
	// The sprite is emitted before the body but collected in template order.
	usage := renderActiveUsage(v, t, &icons)
	install := renderInstall(v, t, &icons, picker, panels, downloads)
	return fmt.Sprintf(`<!DOCTYPE html>
<html lang="%s">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<meta name="robots" content="noindex, nofollow">
<meta name="color-scheme" content="dark">
<title>%s</title>
<style>%s</style>
</head>
<body class="nojs active-sub">
%s
<div class="page">
  %s
  <main class="wrap active-layout">
  <div class="active-column active-column--left">
  %s
  <aside class="active-tools">
    %s
  <details class="active-link" id="sublink">
    <summary>%s</summary>
    <div class="linkrow">
      <input class="link" id="url" value="%s" readonly onclick="this.select()">
      <button class="copy" id="copy-inline">%s</button>
    </div>
    %s
    %s
  </details>

    %s
  </aside>
  </div>
  <div class="active-column active-column--right">
  %s
  %s
  </div>
  </main>

</div>
%s
<!-- Two tags, not one: a throw in either script stops only that one, and the
     page has to survive losing its codes as readily as losing its tabs. -->
<script>%s</script>
<script>%s</script>
</body>
</html>`, v.Lang, escape(v.BrandTitle), pageCSS+noScriptDownloadsCSS, icons.sprite(), noticeHeader(v), usage,
		downloads, escape(t.SubLink), escape(v.SubURL), escape(t.Copy), activeProtocolChips(v, t), "", support,
		install, scan, transfer, qrScript, clientScript(v)), nil
}
