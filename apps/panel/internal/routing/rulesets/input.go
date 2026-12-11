package rulesets

import (
	"encoding/json"
	"fmt"
	"net"
	"net/netip"
	"regexp"
	"strings"
)

// Input is the operator payload shared by create and update.
type Input struct {
	Name             string   `json:"name"`
	Kind             string   `json:"kind"`
	Source           string   `json:"source"`
	Entries          []string `json:"entries"`
	URL              *string  `json:"url"`
	RefreshHours     int32    `json:"refreshHours"`
	ExpectedRevision *int32   `json:"expectedRevision,omitempty"`
}

type Issue struct {
	Field   string `json:"field"`
	Line    int    `json:"line,omitempty"`
	Message string `json:"message"`
}

type ValidationError struct {
	Issues []Issue `json:"issues"`
}

func (e *ValidationError) Error() string {
	if len(e.Issues) == 0 {
		return "invalid rule set"
	}
	return e.Issues[0].Message
}

var domainLabel = regexp.MustCompile(`^[a-z0-9_](?:[a-z0-9_-]{0,61}[a-z0-9_])?$`)

func Parse(body []byte) (Input, error) {
	var in Input
	if err := json.Unmarshal(body, &in); err != nil {
		return Input{}, &ValidationError{Issues: []Issue{{Message: "Invalid JSON"}}}
	}
	var issues []Issue
	in.Name = strings.TrimSpace(in.Name)
	if in.Name == "" || len([]rune(in.Name)) > 100 {
		issues = append(issues, Issue{Field: "name", Message: "Name must contain between 1 and 100 characters"})
	}
	if in.Kind != "domain" && in.Kind != "ip" {
		issues = append(issues, Issue{Field: "kind", Message: "Kind must be domain or ip"})
	}
	if in.Source != "manual" && in.Source != "url" {
		issues = append(issues, Issue{Field: "source", Message: "Source must be manual or url"})
	}
	if in.RefreshHours == 0 {
		in.RefreshHours = 24
	}
	if in.RefreshHours < 1 || in.RefreshHours > 720 {
		issues = append(issues, Issue{Field: "refreshHours", Message: "Refresh hours must be between 1 and 720"})
	}
	if len(in.Entries) > 16384 {
		issues = append(issues, Issue{Field: "entries", Message: "Too many entries"})
	}
	for i, raw := range in.Entries {
		entry := strings.TrimSpace(raw)
		if entry == "" {
			continue
		}
		if len([]rune(entry)) > 1024 || strings.IndexFunc(entry, func(r rune) bool { return r == '\n' || r == '\r' || r == '\u2028' || r == '\u2029' || r == '\u0000' }) >= 0 {
			issues = append(issues, Issue{Field: "entries", Line: i + 1, Message: fmt.Sprintf("Invalid %s entry at line %d", in.Kind, i+1)})
			continue
		}
		if in.Kind == "ip" {
			if !validIPEntry(entry) {
				issues = append(issues, Issue{Field: "entries", Line: i + 1, Message: fmt.Sprintf("Invalid ip entry at line %d", i+1)})
			}
		} else if !validDomainEntry(entry) {
			issues = append(issues, Issue{Field: "entries", Line: i + 1, Message: fmt.Sprintf("Invalid domain entry at line %d", i+1)})
		}
		in.Entries[i] = entry
	}
	if in.Source == "url" && in.URL == nil {
		issues = append(issues, Issue{Field: "url", Message: "Expected a public HTTPS list URL"})
	}
	if in.Source == "manual" && in.URL != nil {
		issues = append(issues, Issue{Field: "url", Message: "URL is only valid for URL sources"})
	}
	if len(issues) != 0 {
		return Input{}, &ValidationError{Issues: issues}
	}
	return in, nil
}

func validIPEntry(s string) bool {
	if strings.Contains(s, "%") {
		return false
	}
	if a, err := netip.ParseAddr(s); err == nil {
		return a.IsValid()
	}
	if p, err := netip.ParsePrefix(s); err == nil {
		return p.IsValid()
	}
	return net.ParseIP(s) != nil
}

func validDomainEntry(s string) bool {
	prefix, value := "domain", s
	if i := strings.IndexByte(s, ':'); i >= 0 {
		prefix, value = s[:i], s[i+1:]
	}
	if value == "" {
		return false
	}
	switch prefix {
	case "domain", "full":
		if len(value) > 253 {
			return false
		}
		for _, label := range strings.Split(value, ".") {
			if !domainLabel.MatchString(label) {
				return false
			}
		}
	case "keyword", "regexp":
		if prefix == "regexp" && (strings.Contains(value, "(?=") || strings.Contains(value, "(?<=") || strings.Contains(value, "\\1")) {
			return false
		}
	default:
		return false
	}
	return true
}
