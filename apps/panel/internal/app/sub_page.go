package app

import (
	"encoding/json"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/mirror"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/publicsub"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/snapshot"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/subpage"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/contract"
)

var languageRange = regexp.MustCompile(`^(ru|en)(?:-[a-z0-9]{1,8})*$`)
var languageQuality = regexp.MustCompile(`^q\s*=\s*(0(?:\.\d{0,3})?|1(?:\.0{0,3})?)$`)

func pageLanguage(q publicsub.Query, page *snapshot.PageSettings) string {
	if q.Lang != "" {
		return q.Lang
	}
	selected, best := "", 0.0
	for _, entry := range strings.Split(strings.ToLower(q.AcceptLanguage), ",") {
		parts := strings.SplitN(entry, ";", 3)
		lang := languageRange.FindStringSubmatch(strings.TrimSpace(parts[0]))
		if lang == nil {
			continue
		}
		quality := 1.0
		if len(parts) >= 2 {
			match := languageQuality.FindStringSubmatch(strings.TrimSpace(parts[1]))
			if match == nil {
				continue
			}
			quality, _ = strconv.ParseFloat(match[1], 64)
		}
		if quality > best {
			selected, best = lang[1], quality
		}
	}
	if page.PageLocale == "en" || page.PageLocale == "ru" {
		if selected != "" {
			return selected
		}
		return page.PageLocale
	}
	if page.DefaultLocale == "en" || page.DefaultLocale == "ru" {
		return page.DefaultLocale
	}
	if selected != "" {
		return selected
	}
	return "en"
}

func pageBase(q publicsub.Query, meta *snapshot.PublicSettings, page *snapshot.PageSettings) subpage.View {
	title := meta.BrandName
	if meta.ProfileTitle != nil {
		title = *meta.ProfileTitle
	} else if title == "" {
		title = "Iceslab"
	}
	view := subpage.View{
		BrandTitle: title, Lang: pageLanguage(q, page),
		SupportURL: publicsub.NormalizeSupportURL(meta.SupportURL),
		AppIDs:     page.AppIDs,
	}
	if t := page.DeadTexts; t != nil {
		view.DeadTexts = &subpage.DeadTexts{
			Expired: (*subpage.LocalizedText)(t.Expired), Limited: (*subpage.LocalizedText)(t.Limited),
			Disabled: (*subpage.LocalizedText)(t.Disabled),
		}
	}
	return view
}

// pageURL only uses the operator's public address and the configured mount.
// No request Host or forwarded header can become a destination for the token.
func (h subscriptionHTTP) pageURL(page *snapshot.PageSettings, token string) string {
	base := h.origin
	if page.PublicHost != "" {
		base = "https://" + page.PublicHost
	}
	if base == "" {
		return ""
	}
	prefix := h.prefix
	if prefix == "" {
		prefix = "/sub"
	}
	return base + prefix + "/" + url.PathEscape(token)
}

func usedTraffic(user contract.UserRecord) int64 {
	if user.TrafficUsedBytes == nil {
		return 0
	}
	return *user.TrafficUsedBytes
}

func setSubscriptionMetadata(header http.Header, meta *snapshot.PublicSettings, user contract.UserRecord, now time.Time) {
	publicsub.SetMetadata(header, publicsub.Metadata{
		ProfileTitle: meta.ProfileTitle, BrandName: meta.BrandName, SupportURL: meta.SupportURL,
		AnnounceTemplate: meta.AnnounceTemplate, UpdateIntervalHours: meta.UpdateIntervalHours,
	}, publicsub.Usage{TrafficLimitBytes: user.TrafficLimitBytes, TrafficUsedBytes: usedTraffic(user), ExpireAt: user.ExpireAt}, now)
}

type missingPageData struct {
	Error      string `json:"error"`
	BrandTitle string `json:"brandTitle"`
	Lang       string `json:"lang"`
	SupportURL string `json:"supportUrl,omitempty"`
}

func (h subscriptionHTTP) missingPage(w http.ResponseWriter, r *http.Request, q publicsub.Query, api bool) {
	meta, page, err := h.held.PageSettings()
	if err != nil || meta == nil || page == nil {
		subscriptionUnavailable(w)
		return
	}
	v := pageBase(q, meta, page)
	if api {
		data := missingPageData{"NOT_FOUND", v.BrandTitle, v.Lang, v.SupportURL}
		writePageJSON(w, r, http.StatusNotFound, data)
		return
	}
	writePageHTML(w, r, http.StatusNotFound, subpage.Missing(v))
}

func (h subscriptionHTTP) subscriberPage(w http.ResponseWriter, r *http.Request, q publicsub.Query, p mirror.Prepared, token, status string, api bool, now time.Time) {
	page, meta := p.PageSettings(), p.PublicSettings()
	if page == nil || meta == nil {
		subscriptionUnavailable(w)
		return
	}
	v := pageBase(q, meta, page)
	v.Now = now
	v.User = subpage.User{Username: p.User.Username, Status: status, TrafficLimitBytes: p.User.TrafficLimitBytes, TrafficUsedBytes: usedTraffic(p.User), ExpireAt: p.User.ExpireAt}
	if status != "revoked" {
		v.SubURL = h.pageURL(page, token)
		if v.SubURL == "" {
			subscriptionUnavailable(w)
			return
		}
	}
	if status != "active" {
		v.Protocols, v.CarriedFormats = []string{}, []string{}
		if api {
			writePageJSON(w, r, http.StatusForbidden, v)
			return
		}
		writePageHTML(w, r, http.StatusForbidden, subpage.Stopped(v))
		return
	}
	if len(q.Protocols) > 0 {
		v.SubURL += "?protocols=" + strings.Join(q.Protocols, ",")
	}
	endpoints, err := p.PageEndpoints(v.Now, v.SubURL)
	if err != nil {
		writeSubscriptionError(w, err, p.Format, q.Template)
		return
	}
	v.Endpoints = endpoints
	if api {
		if !h.held.CanPublish(p, now) {
			subscriptionUnavailable(w)
			return
		}
		setSubscriptionMetadata(w.Header(), meta, p.User, v.Now)
		writePageJSON(w, r, http.StatusOK, v)
		return
	}
	body, err := subpage.Active(v)
	if err != nil {
		subscriptionUnavailable(w)
		return
	}
	if !h.held.CanPublish(p, now) {
		subscriptionUnavailable(w)
		return
	}
	setSubscriptionMetadata(w.Header(), meta, p.User, v.Now)
	writePageHTML(w, r, http.StatusOK, body)
}

func writePageJSON(w http.ResponseWriter, r *http.Request, status int, view any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	if r.Method != http.MethodHead {
		_ = json.NewEncoder(w).Encode(view)
	}
}

func writePageHTML(w http.ResponseWriter, r *http.Request, status int, body string) {
	publicsub.SetHTMLHeaders(w.Header())
	w.WriteHeader(status)
	if r.Method != http.MethodHead {
		_, _ = w.Write([]byte(body))
	}
}
