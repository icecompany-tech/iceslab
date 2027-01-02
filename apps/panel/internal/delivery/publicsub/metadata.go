package publicsub

import (
	"encoding/base64"
	"math"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf16"

	whatwg "github.com/nlnwa/whatwg-url/url"
)

// Metadata is the current public subscription settings projection. The reader
// resolves the default refresh interval (24 hours). SupportURL can be a raw
// stored value from before URL validation was introduced.
type Metadata struct {
	ProfileTitle                            *string
	BrandName, SupportURL, AnnounceTemplate string
	UpdateIntervalHours                     int
}
type Usage struct {
	TrafficLimitBytes *int64
	TrafficUsedBytes  int64
	ExpireAt          *time.Time
}

func NormalizeSupportURL(raw string) string {
	lower := strings.ToLower(trimJS(raw))
	if !strings.HasPrefix(lower, "https://") && !strings.HasPrefix(lower, "http://") && !strings.HasPrefix(lower, "tg://") {
		return ""
	}
	u, err := whatwg.Parse(raw)
	if err != nil {
		return ""
	}
	href := u.Href(false)
	for _, c := range href {
		if c < 0x21 || c > 0x7e {
			return ""
		}
	}
	return href
}

func base64Header(s string) string { return "base64:" + base64.StdEncoding.EncodeToString([]byte(s)) }
func jsInteger(n float64) string   { return strconv.FormatFloat(n, 'f', -1, 64) }

// The service converts database bigint to a JS Number before computing quota
// headers. The remaining byte count and its rounding follow that same value.
func formatBytes(v float64) string {
	units := [...]string{"B", "KiB", "MiB", "GiB", "TiB"}
	i := 0
	for v >= 1024 && i < len(units)-1 {
		v /= 1024
		i++
	}
	if i > 0 && v < 10 {
		return strconv.FormatFloat(math.Round(v*10)/10, 'f', 1, 64) + " " + units[i]
	}
	return jsInteger(math.Round(v)) + " " + units[i]
}

// String.replaceAll with a string replacement, as used by renderAnnounce.
// WHATWG URLs may contain literal dollars, including the replacement tokens.
func replaceAnnounce(s, needle, value string) string {
	if !strings.Contains(value, "$") {
		return strings.ReplaceAll(s, needle, value)
	}
	var b strings.Builder
	start := 0
	for {
		i := strings.Index(s[start:], needle)
		if i < 0 {
			b.WriteString(s[start:])
			return b.String()
		}
		i += start
		b.WriteString(s[start:i])
		start = i + len(needle)
		for j := 0; j < len(value); j++ {
			if value[j] != '$' || j+1 == len(value) {
				b.WriteByte(value[j])
				continue
			}
			switch value[j+1] {
			case '$':
				b.WriteByte('$')
			case '&':
				b.WriteString(needle)
			case 0x60:
				b.WriteString(s[:i])
			case '\'':
				b.WriteString(s[start:])
			default:
				b.WriteByte('$')
				continue
			}
			j++
		}
	}
}

func announce(template, support string, used, total float64, u Usage, now time.Time) string {
	left, days := "∞", "∞"
	if u.TrafficLimitBytes != nil {
		left = formatBytes(max(0, total-used))
	}
	if u.ExpireAt != nil {
		days = jsInteger(max(0, math.Ceil(float64(u.ExpireAt.UnixMilli()-now.UnixMilli())/86_400_000)))
	}
	template = strings.ReplaceAll(template, "{{TRAFFIC_LEFT}}", left)
	template = strings.ReplaceAll(template, "{{DAYS_LEFT}}", days)
	return replaceAnnounce(template, "{{SUPPORT_URL}}", support)
}

func sanitizeFilename(name string) string {
	var b strings.Builder
	for _, r := range name {
		if b.Len() >= 64 {
			break
		}
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '.' || r == '_' || r == '-' {
			b.WriteRune(r)
			continue
		}
		b.WriteByte('_')
		if utf16.RuneLen(r) == 2 && b.Len() < 64 {
			b.WriteByte('_')
		}
	}
	if b.Len() == 0 {
		return "subscription"
	}
	return b.String()
}

// PageLanguage preserves the legacy panel-locale priority until an operator
// explicitly configures a page locale.
func (q Query) PageLanguage(pageLocale, defaultLocale string) string {
	if q.Lang != "" {
		return q.Lang
	}
	rangeRE := regexp.MustCompile(`^(ru|en)(?:-[a-z0-9]{1,8})*$`)
	weightRE := regexp.MustCompile(`^q\s*=\s*(0(?:\.\d{0,3})?|1(?:\.0{0,3})?)$`)
	selected := ""
	best := 0.0
	for entry := range strings.SplitSeq(q.AcceptLanguage, ",") {
		parts := strings.SplitN(strings.ToLower(trimJS(entry)), ";", 3)
		lang := rangeRE.FindStringSubmatch(trimJS(parts[0]))
		if len(lang) == 0 {
			continue
		}
		weight := "q=1"
		if len(parts) > 1 {
			weight = trimJS(parts[1])
		}
		m := weightRE.FindStringSubmatch(weight)
		if len(m) == 0 {
			continue
		}
		v, _ := strconv.ParseFloat(m[1], 64)
		if v > best {
			selected = lang[1]
			best = v
		}
	}
	if pageLocale != "" {
		if selected != "" {
			return selected
		}
		return pageLocale
	}
	if defaultLocale != "" {
		return defaultLocale
	}
	if selected != "" {
		return selected
	}
	return "en"
}
