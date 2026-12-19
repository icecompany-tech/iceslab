package publicsub

import (
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/httpjson"
)

// Parse handles both GET forms after ValidateToken and the canary hook.
// The router supplies nil for an absent client path segment, or its decoded value.
func Parse(r *http.Request, client *string) (Query, *Error) {
	q, err := parseQuery(httpjson.ParseQuery(r.URL.RawQuery), client)
	if err != nil {
		return Query{}, err
	}
	q.UserAgent = r.UserAgent()
	q.Accept = strings.Join(r.Header.Values("Accept"), ", ")
	q.AcceptLanguage = strings.Join(r.Header.Values("Accept-Language"), ", ")
	q.HTML = q.Format == "" && strings.Contains(strings.ToLower(q.Accept), "text/html")
	hwid := strings.Join(r.Header.Values("X-Hwid"), ", ")
	if httpjson.UTF16Length(hwid) <= 255 {
		q.HWID = hwid
	}
	country := r.Header.Values("Cf-Ipcountry")
	if len(country) == 0 {
		country = r.Header.Values("X-Country-Code")
	}
	q.Country = strings.Join(country, ", ")
	return q, nil
}

func (e *Error) Write(w http.ResponseWriter) {
	w.Header().Del("Content-Disposition")
	// Fastify emits these public refusal fields in insertion order. Clients may
	// compare the response bytes, including on an empty protocol selection.
	switch e.Body["error"] {
	case "HWID_LIMIT", "SUBSCRIPTION_PROTOCOL_UNKNOWN", "SUBSCRIPTION_PROTOCOL_EMPTY":
		body := struct {
			Error     any `json:"error"`
			Message   any `json:"message"`
			Active    any `json:"active,omitempty"`
			Limit     any `json:"limit,omitempty"`
			Protocol  any `json:"protocol,omitempty"`
			Known     any `json:"known,omitempty"`
			Protocols any `json:"protocols,omitempty"`
			Available any `json:"available,omitempty"`
		}{e.Body["error"], e.Body["message"], e.Body["active"], e.Body["limit"], e.Body["protocol"], e.Body["known"], e.Body["protocols"], e.Body["available"]}
		httpjson.Write(w, e.Status, body)
	default:
		httpjson.Write(w, e.Status, e.Body)
	}
}

// SetMetadata is called after successful generation, also for the HTML page
// and later format-specific refusals. It leaves the HWID gauge untouched.
func SetMetadata(h http.Header, m Metadata, u Usage, now time.Time) {
	title := m.BrandName
	if m.ProfileTitle != nil {
		title = *m.ProfileTitle
	}
	if title != "" {
		h.Set("Profile-Title", base64Header(title))
	}
	h.Set("Profile-Update-Interval", strconv.Itoa(m.UpdateIntervalHours))
	support := NormalizeSupportURL(m.SupportURL)
	if support != "" {
		h.Set("Support-URL", support)
	}
	used := max(0, float64(u.TrafficUsedBytes))
	total := 0.0
	if u.TrafficLimitBytes != nil {
		total = float64(*u.TrafficLimitBytes)
	}
	var expiry int64
	if u.ExpireAt != nil {
		expiry = u.ExpireAt.Unix()
	}
	h.Set("Subscription-Userinfo", "upload=0; download="+jsInteger(used)+"; total="+jsInteger(total)+"; expire="+strconv.FormatInt(expiry, 10))
	if m.AnnounceTemplate != "" {
		if msg := announce(m.AnnounceTemplate, support, used, total, u, now); msg != "" {
			h.Set("Announce", base64Header(msg))
		}
	}
}

// SetFileHeaders applies only to a successful config. Pass the selected node
// label for an explicit ?node= (the supplied value when it has no label).
func SetFileHeaders(h http.Header, format, username, nodeLabel string, download bool) {
	content := "text/plain; charset=utf-8"
	ext := "txt"
	switch format {
	case "clash", "mihomo", "stash", "clash-legacy":
		content = "text/yaml; charset=utf-8"
		if format == "clash" {
			ext = "yaml"
		}
	case "json", "singbox", "xrayjson", "xrayjson-array", "xkeen", "outline":
		content = "application/json; charset=utf-8"
		ext = "json"
	case "wgconf", "surge", "quantumultx", "loon":
		ext = "conf"
	}
	h.Set("Content-Type", content)
	h.Del("Content-Disposition")
	filename := sanitizeFilename(username)
	part := ""
	if nodeLabel != "" {
		part = "-" + sanitizeFilename(nodeLabel)
	}
	switch {
	case format == "wgconf":
		filename += part + ".conf"
	case format == "xkeen":
		filename += "-xkeen.json"
	case download && format != "plain":
		filename += part + "-" + format + "." + ext
	default:
		return
	}
	h.Set("Content-Disposition", `attachment; filename="`+filename+`"`)
}

// SetHWID writes the gauge before a possible denial, including for unlimited users.
func SetHWID(h http.Header, active int, limit *int) {
	value := "unlimited"
	if limit != nil {
		value = strconv.Itoa(*limit)
	}
	h.Set("X-Hwid-Active", strconv.Itoa(active)+"/"+value)
}

func SetHTMLHeaders(h http.Header) {
	h.Del("Content-Disposition")
	h.Set("Content-Type", "text/html; charset=utf-8")
	h.Set("Referrer-Policy", "no-referrer")
}
