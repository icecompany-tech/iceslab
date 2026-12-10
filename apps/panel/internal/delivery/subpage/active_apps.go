package subpage

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
)

func platformLabel(platform string, t pageLabels) string {
	if platform == "router" {
		return t.RouterLabel
	}
	return activeRegistry.PlatformLabel[platform]
}

func platformApps(platform string, v View, protocols []string, hasAWG, hasOutline bool) []subscriptionApp {
	var apps []subscriptionApp
	for _, app := range activeRegistry.Apps {
		if !includeApp(v, app.ID) || !slices.Contains(app.Platforms, platform) || !slices.ContainsFunc(app.Protocols, func(p string) bool {
			return slices.Contains(protocols, p)
		}) {
			continue
		}
		switch app.Action.Kind {
		case "outline":
			if !hasOutline {
				continue
			}
		case "deeplink", "manual":
		default:
			if !hasAWG {
				continue
			}
		}
		apps = append(apps, app)
	}
	return apps
}

func splitPlatformApps(apps []subscriptionApp) ([]subscriptionApp, []subscriptionApp) {
	var row, rest []subscriptionApp
	picked := make(map[string]bool)
	for _, allowed := range []func(subscriptionApp) bool{
		func(a subscriptionApp) bool { return a.Recommended },
		func(a subscriptionApp) bool { return !a.Advanced },
		func(subscriptionApp) bool { return true },
	} {
		for _, app := range apps {
			if len(row) == 4 {
				break
			}
			if allowed(app) && !picked[app.ID] {
				row = append(row, app)
				picked[app.ID] = true
			}
		}
	}
	for _, app := range apps {
		if !picked[app.ID] {
			rest = append(rest, app)
		}
	}
	return row, rest
}

func appRows(apps []subscriptionApp, raw string, icons *iconSheet, cls string, per int, selected string) string {
	var b strings.Builder
	for i := 0; i < len(apps); i += per {
		chunk := apps[i:min(i+per, len(apps))]
		b.WriteString(`<div class="` + cls + `">`)
		for _, app := range chunk {
			b.WriteString(renderAppCard(app, raw, icons, app.Name == selected))
		}
		b.WriteString(strings.Repeat(`<span class="spacer"></span>`, per-len(chunk)))
		b.WriteString("</div>")
	}
	return b.String()
}

func renderAllApps(platform, raw string, count int, rest []subscriptionApp, t pageLabels, icons *iconSheet) string {
	label := platformLabel(platform, t)
	if len(rest) == 0 {
		return `<div class="note-strip">` + icons.draw("AlertCircle", "ic") + `<div class="note-strip__text">` +
			escape(strings.Replace(t.WholeList, "{p}", label, 1)) + "</div></div>"
	}
	var plain, advanced []subscriptionApp
	for _, app := range rest {
		if app.Advanced {
			advanced = append(advanced, app)
		} else {
			plain = append(plain, app)
		}
	}
	toggle := icons.draw("chevron", "ic ic--sel")
	group := func(title string, apps []subscriptionApp) string {
		if len(apps) == 0 {
			return ""
		}
		return `<div class="all-apps__group"><div class="all-apps__group-title">` + escape(title) + "</div>" +
			appRows(apps, raw, icons, "all-apps__row", 3, "") + "</div>"
	}
	return fmt.Sprintf(`<div class="all-apps" data-all-apps>
      <div class="all-apps__top">
        <div class="all-apps__line">
          <span class="all-apps__title">%s</span>
          <span class="all-apps__count">%d</span>
          <button class="all-apps__toggle" type="button" data-toggle-all aria-expanded="false">
            <span>%s</span>%s
          </button>
        </div>
        <div class="all-apps__note">%s</div>
      </div>
      <div class="all-apps__body">
        %s%s
      </div>
    </div>`, escape(strings.Replace(t.AllApps, "{p}", label, 1)), count, escape(t.ShowAll), toggle,
		escape(t.AllAppsNote), group(t.GroupPlain, plain), group(t.GroupAdvanced, advanced))
}

func awgNodeID(n AWGNode) string {
	if n.ID != "" {
		return n.ID
	}
	return n.NodeName
}

func renderSetupSteps(platform string, v View, protocols []string, hasAWG bool, first subscriptionApp, t pageLabels, icons *iconSheet) string {
	step := func(steps []subscriptionStep, i int, key, tone, box, body string) string {
		if i >= len(steps) {
			return ""
		}
		word := steps[i]
		return `<div class="step` + box + `"><div class="step__num` + tone + `">` + icons.draw(key, "ic") +
			`</div><div class="step__col"><div class="step__title">` + escape(word.Title) +
			`</div><div class="step__text">` + escape(word.Text) + "</div>" + body + "</div></div>"
	}
	var b strings.Builder
	switch platform {
	case "androidtv", "appletv":
		field := `<div class="step__field"><div class="step__field-label">` + escape(t.EnterOnTv) +
			`</div><div class="step__field-value">` + escape(v.SubURL) + "</div></div>"
		b.WriteString(step(t.StepsTv, 0, "DownloadIcon", "", "", ""))
		b.WriteString(step(t.StepsTv, 1, "qr", "", " step--highlight", field))
		b.WriteString(step(t.StepsTv, 2, "help", " step__num--info", "", ""))
		b.WriteString(step(t.StepsTv, 3, "Check", " step__num--ok", "", ""))
	case "router":
		if hasAWG {
			var confs strings.Builder
			for _, n := range v.AWGNodes {
				href := pageQuery(v.SubURL, "format=wgconf&node="+pageEncodeComponent(awgNodeID(n)))
				confs.WriteString(`<a class="conf-row"` + pageAttribute("href", href) + `><span class="conf-row__name">` +
					escape(n.NodeName) + `</span><span class="conf-row__file">awg-` + escape(n.NodeName) + ".conf</span></a>")
			}
			b.WriteString(step(t.StepsRouter, 0, "DownloadIcon", "", "", `<div class="conf-list">`+confs.String()+"</div>"))
			b.WriteString(step(t.StepsRouter, 1, "Plus", "", "", ""))
			b.WriteString(step(t.StepsRouter, 2, "alert", " step__num--warn", " step--warn", ""))
			b.WriteString(step(t.StepsRouter, 3, "Check", " step__num--ok", "", ""))
		}
		if slices.ContainsFunc(protocols, func(p string) bool { return p != "amneziawg" }) {
			b.WriteString(step(t.StepsRouter, 4, "help", " step__num--info", "", ""))
		}
	default:
		action := func(attr, href, label, key, extras string, visible bool) string {
			flags, name := "", first.Name
			if !visible {
				flags, name, href = " hidden", "", "#"
			}
			return `<div class="step__buttons"` + flags + `><a class="step-btn" ` + attr + pageAttribute("href", href) +
				extras + ">" + icons.draw(key, "ic") + "<span>" + escape(label) +
				" <b data-app-label>" + escape(name) + "</b></span></a></div>"
		}
		get := action("data-app-get", first.Site, t.StepGet, "ExternalLink", ` target="_blank" rel="noopener noreferrer"`, first.Site != "")
		link, _ := appAddURL(first.Action, v.SubURL)
		put := action("data-app-put", link, t.StepAdd, "Plus", "", first.Action.Kind == "deeplink")
		if len(t.StepsGeneric) > 2 {
			put += `<small class="step__help">` + escape(t.StepsGeneric[2].Text) + "</small>"
		}
		b.WriteString(step(t.StepsGeneric, 0, "DownloadIcon", "", "", get))
		b.WriteString(step(t.StepsGeneric, 1, "Plus", "", "", put))
		b.WriteString(step(t.StepsGeneric, 3, "Check", " step__num--ok", "", ""))
	}
	return b.String()
}

func renderPlatform(platform string, v View, protocols []string, hasAWG, hasOutline bool, t pageLabels, icons *iconSheet) string {
	apps := platformApps(platform, v, protocols, hasAWG, hasOutline)
	if len(apps) == 0 {
		return ""
	}
	row, rest := splitPlatformApps(apps)
	var b strings.Builder
	b.WriteString(`<p class="apps-guide">` + escape(strings.Replace(t.ChooseApp, "{app}", row[0].Name, 1)) + `</p><div class="apps">`)
	b.WriteString(appRows(row, v.SubURL, icons, "apps__row", 4, row[0].Name))
	if len(v.MTProtoNodes) == 0 && len(v.TelegramProxies) == 0 && slices.Contains(protocols, "mtproto") &&
		slices.Contains([]string{"ios", "android", "windows", "macos", "linux"}, platform) {
		b.WriteString(`<div class="tg-row"><div class="tg-row__col"><div class="tg-row__name">` + escape(t.Telegram) +
			`</div><div class="tg-row__note">` + escape(t.TelegramNote) + `</div></div><span class="tg-row__mark">` +
			icons.draw("Telegram", "mrk-big") + "</span></div>")
	}
	b.WriteString("</div>")
	b.WriteString(renderAllApps(platform, v.SubURL, len(apps), rest, t, icons))
	b.WriteString(`<div class="connect-steps">` + renderSetupSteps(platform, v, protocols, hasAWG, row[0], t, icons) + "</div>")
	return b.String()
}

func platformOption(attr, id, label, icon string, selected bool, icons *iconSheet) string {
	class := "platform__item"
	if selected {
		class += " is-on"
	}
	return `<button` + pageAttribute("class", class) + ` type="button" role="option"` + pageAttribute(attr, id) +
		pageAttribute("aria-selected", strconv.FormatBool(selected)) + ">" + icons.draw(icon, "ic") + "<span>" + escape(label) + "</span></button>"
}

func renderPlatforms(v View, t pageLabels, icons *iconSheet) (picker, panels string) {
	protocols := v.Protocols
	empty := len(protocols) == 0
	if empty {
		protocols = activeRegistry.ProtocolNames
	}
	var platforms []string
	var bodies []string
	for _, p := range activeRegistry.PlatformOrder {
		body := renderPlatform(p, v, protocols, len(v.AWGNodes) > 0 || empty, len(v.OutlineNodes) > 0 || empty, t, icons)
		if body != "" {
			platforms = append(platforms, p)
			bodies = append(bodies, body)
		}
	}
	if len(platforms) == 0 {
		return "", ""
	}
	var menu, sections strings.Builder
	for i, p := range platforms {
		label := platformLabel(p, t)
		menu.WriteString(platformOption("data-pick", p, label, activeRegistry.PlatformGlyph[p], i == 0, icons))
		class := "panel"
		if i == 0 {
			class += " is-on"
		}
		sections.WriteString("<section" + pageAttribute("class", class) + pageAttribute("data-platform", p) +
			pageAttribute("aria-label", t.Setup+", "+label) + ">" + bodies[i] + "</section>")
	}
	first := platforms[0]
	picker = fmt.Sprintf(`<div class="platform" data-platform-picker>
      <button class="platform__btn" type="button" data-platform-btn aria-haspopup="listbox" aria-expanded="false" aria-label="%s">
        <span data-platform-icon>%s</span>
        <span data-platform-name>%s</span>
        %s
      </button>
      <div class="platform__menu" role="listbox">%s</div>
    </div>`, escape(t.PickPlatformBtn), icons.draw(activeRegistry.PlatformGlyph[first], "ic"),
		escape(platformLabel(first, t)), icons.draw("selector", "ic ic--sel"), menu.String())
	return picker, sections.String()
}
