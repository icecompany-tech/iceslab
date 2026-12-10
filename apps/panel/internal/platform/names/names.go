// Package names orders and lower-cases names the way the old backend does, so a
// list the panel renders comes out in the same order on both sides. The old backend
// sorts with String.prototype.localeCompare under en-US and lower-cases with
// toLowerCase; neither is byte order nor strings.ToLower (bets/c2-core.md, the
// comparator vector of 06.11).
package names

import (
	"strings"
	"unicode"

	"golang.org/x/text/cases"
	"golang.org/x/text/collate"
	"golang.org/x/text/language"
)

// Compare is localeCompare under en-US: negative, zero or positive. A collator is
// not safe for concurrent use, so each call takes its own.
func Compare(a, b string) int {
	return collate.New(language.AmericanEnglish).CompareString(a, b)
}

// Trim removes ECMAScript whitespace and line terminators (String.prototype.trim).
func Trim(s string) string {
	return strings.TrimFunc(s, func(r rune) bool {
		return unicode.Is(unicode.Zs, r) || strings.ContainsRune("\t\n\v\f\r\uFEFF\u2028\u2029", r)
	})
}

// Lower is toLowerCase: "İstanbul" keeps its dot as a combining mark and a final
// sigma becomes ς, where strings.ToLower does neither.
func Lower(s string) string {
	return cases.Lower(language.Und).String(s)
}
