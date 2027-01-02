package contract

import (
	"context"
	"regexp"
	"strings"
	"time"
	"unicode/utf16"

	"github.com/google/uuid"
)

// Request is a subscription request as the history keeps it.
type Request struct {
	UserAgent   *string
	RequestedAt time.Time
}

// Rule is a User-Agent rule that matched: the format it answers with.
type Rule struct {
	Name, Format string
	TemplateName *string
}

// Requests answers about the subscription requests and the rules that answer them.
type Requests struct{ store *store }

// Last gives a user's newest request, nil when there is none.
func (r *Requests) Last(ctx context.Context, user uuid.UUID) (*Request, error) {
	return r.store.lastRequest(ctx, user)
}

// uaMaxLength is UA_MAX_LENGTH (srr.service.ts): the part of a User-Agent matched.
const uaMaxLength = 256

// RuleRow is a stored enabled rule.
type RuleRow struct {
	Name, Pattern, Format string
	TemplateName          *string
}

// Match gives the first enabled rule by priority whose pattern matches the
// User-Agent, nil for none or no User-Agent (matchRuleForUserAgent). A pattern that
// does not compile is not served.
func (r *Requests) Match(ctx context.Context, userAgent *string) (*Rule, error) {
	if userAgent == nil || *userAgent == "" {
		return nil, nil
	}
	rules, err := r.store.rules(ctx)
	if err != nil {
		return nil, err
	}
	units := utf16.Encode([]rune(*userAgent))
	if len(units) > uaMaxLength {
		units = units[:uaMaxLength]
	}
	ua := string(utf16.Decode(units))
	for _, row := range rules {
		re, fold, ok := compileRule(row.Pattern)
		if !ok {
			continue
		}
		in := ua
		if fold {
			in = strings.ToLower(ua)
		}
		if re.MatchString(in) {
			return &Rule{Name: row.Name, Format: row.Format, TemplateName: row.TemplateName}, nil
		}
	}
	return nil, nil
}

// compileRule is compileLinearRule (linear-regex.ts:102-110) on Go's linear engine:
// a leading (?flags) becomes flags, i becomes folding, m and s pass, the rest is
// dropped. JavaScript and Go read a few constructs apart; both engines refuse
// backreferences and lookarounds.
func compileRule(pattern string) (*regexp.Regexp, bool, bool) {
	body, flags := pattern, ""
	if m := regexp.MustCompile(`^\(\?([imsux]+)\)([\s\S]*)$`).FindStringSubmatch(pattern); m != nil {
		flags = regexp.MustCompile(`[^ims]`).ReplaceAllString(m[1], "")
		body = m[2]
	}
	fold := strings.Contains(flags, "i")
	rest := strings.Replace(flags, "i", "", 1)
	if fold {
		body = foldPatternCase(body)
	}
	if rest != "" {
		body = "(?" + rest + ")" + body
	}
	re, err := regexp.Compile(body)
	if err != nil {
		return nil, false, false
	}
	return re, fold, true
}

// foldPatternCase lowercases the literal letters of a pattern and keeps every escape,
// with the name in \p{...} (linear-regex.ts:69-94).
func foldPatternCase(pattern string) string {
	var out strings.Builder
	rs := []rune(pattern)
	for i := 0; i < len(rs); i++ {
		c := rs[i]
		if c != '\\' {
			out.WriteString(strings.ToLower(string(c)))
			continue
		}
		if i+1 >= len(rs) {
			out.WriteRune(c)
			continue
		}
		next := rs[i+1]
		out.WriteRune(c)
		out.WriteRune(next)
		i++
		if (next == 'p' || next == 'P' || next == 'u') && i+1 < len(rs) && rs[i+1] == '{' {
			if end := strings.IndexRune(string(rs[i+1:]), '}'); end != -1 {
				tail := []rune(string(rs[i+1:])[:end+1])
				out.WriteString(string(tail))
				i += len(tail)
			}
		}
	}
	return out.String()
}
