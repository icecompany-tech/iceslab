package subpage

import (
	"math"
	"strconv"
	"strings"
	"time"
)

var htmlEscaper = strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", "\"", "&quot;", "'", "&#39;") //nolint:gochecknoglobals // This immutable HTML replacement table is safe for concurrent use.

func escape(s string) string { return htmlEscaper.Replace(s) }

func formatDate(t *time.Time, lang string, compact bool) string {
	if t == nil {
		return ""
	}
	d := t.UTC()
	if lang != "ru" {
		return d.Format("January 2, 2006")
	}
	months := [...]string{"января", "февраля", "марта", "апреля", "мая", "июня", "июля", "августа", "сентября", "октября", "ноября", "декабря"}
	sep := ", "
	if compact {
		sep = " "
	}
	return strconv.Itoa(d.Day()) + " " + months[d.Month()-1] + sep + strconv.Itoa(d.Year())
}

func formatBytes(n int64) string {
	if n <= 0 {
		return "0 B"
	}
	units := [...]string{"B", "KiB", "MiB", "GiB", "TiB"}
	value := float64(n)
	i := 0
	for value >= 1024 && i < len(units)-1 {
		value /= 1024
		i++
	}
	if i == 0 || value >= 100 {
		return strconv.FormatFloat(math.Round(value), 'f', 0, 64) + " " + units[i]
	}
	return strconv.FormatFloat(math.Round(value*10)/10, 'f', 1, 64) + " " + units[i]
}

func localizedGiB(n int64, lang string) string {
	s := strconv.FormatFloat(math.Round(float64(n)/(1<<30)*10)/10, 'f', -1, 64)
	whole, fraction, _ := strings.Cut(s, ".")
	group, decimal := ",", "."
	if lang == "ru" {
		group, decimal = "\u00a0", ","
	}
	for i := len(whole) - 3; i > 0; i -= 3 {
		whole = whole[:i] + group + whole[i:]
	}
	if fraction != "" {
		return whole + decimal + fraction
	}
	return whole
}

type noticeMessage struct{ Badge, Title, Body string }

type noticeCard struct {
	Language, MissingTitle, MissingBody, MissingHelp string
	ExpiredDate, Contact, Link, Copy                 string
	States                                           map[string]noticeMessage
}

func noticeHeader(v View) string {
	words := activeRegistry.Labels[v.Lang]
	link := func(lang, label string) string {
		class, current := "lng", ""
		if v.Lang == lang {
			class, current = "lng on", ` aria-current="true"`
		}
		query := "?lang=" + lang
		if v.ProtocolSwitch != nil && len(v.ProtocolSwitch.Selected) > 0 {
			query = "?protocols=" + strings.Join(v.ProtocolSwitch.Selected, ",") + "&lang=" + lang
		}
		return `<a class="` + class + `" href="` + escape(query) + `" hreflang="` + lang + `"` + current + `>` + label + `</a>`
	}
	return `<header class="stopped-head">
    <strong>` + escape(v.BrandTitle) + `</strong>
    <details><summary aria-label="` + words.StoppedCard.Language + `">` + escape(strings.ToUpper(v.Lang)) + ` <span aria-hidden="true">⌄</span></summary>
      <nav aria-label="` + words.StoppedCard.Language + `">` + link("ru", "Русский") + link("en", "English") + `</nav>
    </details>
  </header>`
}

func noticeSupport(v View, icon string) string {
	if v.SupportURL == "" {
		return ""
	}
	return `<a class="support" href="` + escape(v.SupportURL) + `" rel="noopener noreferrer">` + icon + activeRegistry.Labels[v.Lang].StoppedCard.Contact + `</a>`
}

func Missing(v View) string {
	w := activeRegistry.Labels[v.Lang]
	body := w.StoppedCard.MissingBody
	if v.SupportURL != "" {
		body = w.StoppedCard.MissingHelp
	}
	return `<!DOCTYPE html><html lang="` + escape(v.Lang) + `"><head>
<meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1">
<meta name="robots" content="noindex, nofollow"><meta name="color-scheme" content="dark">
<title>` + escape(v.BrandTitle) + `</title><style>` + pageCSS + `</style></head>
<body class="stopped"><div class="stopped-page">` + noticeHeader(v) + `
<main class="stopped-main"><section class="stopped-card stopped-link">
<div><h1>` + w.StoppedCard.MissingTitle + `</h1><p class="stopped-reason">` + body + `</p></div>
` + noticeSupport(v, "") + `
</section></main></div></body></html>`
}

func noticeReason(v View, fallback string) string {
	if v.DeadTexts == nil {
		return fallback
	}
	var text *LocalizedText
	switch v.User.Status {
	case "expired":
		text = v.DeadTexts.Expired
	case "limited":
		text = v.DeadTexts.Limited
	case "disabled":
		text = v.DeadTexts.Disabled
	}
	if text != nil {
		s := text.EN
		if v.Lang == "ru" {
			s = text.RU
		}
		if s = strings.TrimSpace(s); s != "" {
			return s
		}
	}
	return fallback
}

func noticeUsage(v View, w pageLabels) (string, string) {
	u := v.User
	if u.Status != "limited" {
		label, value := w.Expires, w.NoExpiry
		if u.Status == "expired" {
			label = w.StoppedCard.ExpiredDate
		}
		if u.ExpireAt != nil {
			value = formatDate(u.ExpireAt, v.Lang, true)
		}
		return label, value
	}
	total := w.Unlimited
	if u.TrafficLimitBytes != nil && *u.TrafficLimitBytes > 0 {
		if *u.TrafficLimitBytes >= 1<<30 && u.TrafficUsedBytes >= 1<<30 {
			join, unit := " of ", " GiB"
			if v.Lang == "ru" {
				join, unit = " из ", " ГиБ"
			}
			return w.Traffic, localizedGiB(u.TrafficUsedBytes, v.Lang) + join + localizedGiB(*u.TrafficLimitBytes, v.Lang) + unit
		}
		total = formatBytes(*u.TrafficLimitBytes)
	}
	return w.Traffic, formatBytes(u.TrafficUsedBytes) + " / " + total
}

func noticeGlyph(path string) string {
	return `<svg aria-hidden="true" width="15" height="15" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><path d="` + path + `"/></svg>`
}

func Stopped(v View) string {
	w := activeRegistry.Labels[v.Lang]
	msg := w.StoppedCard.States[v.User.Status]
	row, link, script := "", "", ""
	if v.User.Status != "revoked" {
		label, value := noticeUsage(v, w)
		row = `<div class="stopped-row"><span>` + label + `</span><b>` + escape(value) + `</b></div>`
		link = `<section class="stopped-card stopped-link" id="sublink">
      <label for="url">` + w.StoppedCard.Link + `</label>
      <input id="url" readonly value="` + escape(v.SubURL) + `">
      <button id="copy-inline" type="button">` + noticeGlyph("M9 9 H21 V21 H9 Z M15 9 V3 H3 V15 H9") + `<span>` + w.StoppedCard.Copy + `</span></button>
      <p>` + w.DeadLinkNote + `</p>
    </section>`
		script = "<script>" + clientScript(v) + "</script>"
	}
	return `<!DOCTYPE html>
<html lang="` + escape(v.Lang) + `">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<meta name="robots" content="noindex, nofollow">
<meta name="color-scheme" content="dark">
<title>` + escape(v.BrandTitle) + `</title>
<style>` + pageCSS + `</style>
</head>
<body class="nojs stopped">

<div class="stopped-page">
  ` + noticeHeader(v) + `
  <main class="stopped-main">
    <section class="stopped-card stopped-sub-card" data-status="` + escape(v.User.Status) + `">
      <div class="stopped-row"><strong class="stopped-name">` + escape(v.User.Username) + `</strong><span class="stopped-badge">` + msg.Badge + `</span></div>
      <div><h1>` + msg.Title + `</h1>
      <p class="stopped-reason">` + escape(noticeReason(v, msg.Body)) + `</p></div>
      ` + row + `
      ` + noticeSupport(v, noticeGlyph("M4 5 H20 V17 H9 L4 21 Z")) + `
    </section>
    ` + link + `
  </main></div>

<!-- Two tags, not one: a throw in either script stops only that one, and the
     page has to survive losing its codes as readily as losing its tabs. -->

` + script + `
</body>
</html>`
}
