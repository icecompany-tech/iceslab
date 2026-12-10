package corereleases

import (
	"encoding/json"
	"github.com/google/uuid"
	"golang.org/x/text/cases"
	"golang.org/x/text/language"
	"golang.org/x/text/unicode/norm"
	"math"
	"slices"
	"strings"
	"unicode"
	"unicode/utf16"
)

type fields struct {
	m   obj
	err error
}

func (f *fields) fail(path string) {
	if f.err == nil {
		f.err = invalid(path)
	}
}
func (f *fields) str(k string, accept func(string) bool) string {
	s, ok := f.m[k].(string)
	if !ok || accept != nil && !accept(s) {
		f.fail(k)
	}
	return s
}
func (f *fields) b(k string) bool {
	x, ok := f.m[k].(bool)
	if !ok {
		f.fail(k)
	}
	return x
}
func (f *fields) number(k string, min, max int) int {
	x, ok := f.m[k].(json.Number)
	n, e := x.Float64()
	if !ok || e != nil || n < float64(min) || n > float64(max) || math.Trunc(n) != n {
		f.fail(k)
	}
	return int(n)
}
func (f *fields) repo(k string) string {
	s := f.str(k, nil)
	r, ok := repoSlug(s)
	if !ok {
		f.fail(k)
	}
	return r
}
func (f *fields) interval() int32 {
	n := f.number("intervalHours", 1, 24)
	if n != 1 && n != 6 && n != 24 {
		f.fail("intervalHours")
	}
	return int32(n)
}
func (f *fields) strict(keys ...string) {
	for k := range f.m {
		if !slices.Contains(keys, k) {
			f.fail("")
			return
		}
	}
}
func parseFields(v any) fields {
	m, ok := v.(map[string]any)
	if !ok {
		return fields{err: invalid("")}
	}
	return fields{m: m}
}
func normName(n string) string      { return cases.Lower(language.Und).String(norm.NFKC.String(n)) }
func ordinal(s string) bool         { _, e := uuid.Parse(s); return e == nil }
func supportedArch(k string) bool   { return slices.Contains(arches, k) }
func validateVersion(s string) bool { return len(s) <= 64 && versionRE.MatchString(s) }
func shortText(s string) bool       { return len(s) <= 2048 }
func entryInput(v any) (entry, string, error) {
	f := parseFields(v)
	name := strings.TrimSpace(f.str("name", nil))
	if name == "" || len(utf16.Encode([]rune(name))) > 64 || strings.ContainsFunc(name, func(c rune) bool { return unicode.Is(unicode.Cc, c) || unicode.Is(unicode.Cf, c) }) {
		f.fail("name")
	}
	adapter := f.str("adapter", managed)
	source := f.str("source", func(k string) bool { return k == "custom" || k == "github" })
	var repo *string
	if val, ok := f.m["repository"]; ok && val != nil {
		repo = new(f.repo("repository"))
	}
	f.strict("name", "adapter", "source", "repository")
	if (source == "github") != (repo != nil) {
		f.fail("repository")
	}
	if f.err != nil {
		return entry{}, "", f.err
	}
	k := normName(name)
	for _, r := range static.Inventory["en"] {
		if normName(r.Name) == k || normName(r.ID) == k {
			return entry{}, "", deny(409, "CATALOG_NAME_EXISTS")
		}
	}
	return entry{Name: name, Adapter: adapter, Source: source, Repository: repo}, k, nil
}
