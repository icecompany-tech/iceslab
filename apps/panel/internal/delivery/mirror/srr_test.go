package mirror

import (
	"errors"
	"strings"
	"testing"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/snapshot"
)

func TestLinearRuleGrammar(t *testing.T) {
	for _, tc := range []struct {
		pattern string
		match   []string
		miss    []string
	}{
		{`^a{01}$`, []string{"a"}, []string{"aa", "a{01}"}},
		{`^(ab)\10$`, []string{"ab\b"}, []string{"abab0"}},
		{`^[\1]\18\400\8\9\08$`, []string{"\x01\x018 089\x008"}, nil},
		{`^[\141-\143]$`, []string{"a", "c"}, []string{"d"}},
		{`^[\d-a]$`, []string{"2", "-", "a"}, []string{"A"}},
		{`^[\S ]$`, []string{"x", " ", "\u0085"}, []string{"\r", "\u00a0", "\ufeff"}},
		{`^(?<client>Happ|Streisand)/[\d]+$`, []string{"Happ/1", "Streisand/01"}, []string{"Happ"}},
		{`^(?<a>q\k<a>\1)$`, []string{"q"}, []string{"qq"}},
		{`^\k<unbound>\xG1\u$`, []string{"k<unbound>xG1u"}, nil},
		{`(?i)^\p{Lu}$`, nil, []string{"P{Lu}", "p{lu}"}},
		{`^\cA[\c_]\v$`, []string{"\x01\x1f\v"}, nil},
		{`^(?:a{16})+$`, []string{strings.Repeat("a", 16)}, []string{strings.Repeat("a", 15)}},
		{`^(?:a{4}){4}$`, []string{strings.Repeat("a", 16)}, nil},
		{`^(?:a?){15,}$`, []string{"", "aaaa"}, []string{"b"}},
		{`^(?:(?:a{16}){16}){0}$`, []string{""}, []string{"a"}},
		{`^(?=x)?ok$`, []string{"ok"}, []string{"xok"}},
		{`^(?:^){17}x$`, []string{"x"}, []string{"xx"}},
		{`(?m)^ok$`, []string{"x\r\rok\u2029y", "x\u2028ok\r"}, []string{"x ok y"}},
		{`^\b[^\w]*a\b$`, []string{"a"}, []string{"ä", " a"}},
		{`^..$`, []string{"😀"}, []string{"a", "\na"}},
		{`(?s)^.$`, []string{"\n", "\u2029"}, []string{"😀"}},
		{`[]`, nil, []string{"", "x", "😀"}},
		{`^[^]$`, []string{"\r", "\ufeff"}, []string{""}},
	} {
		t.Run(tc.pattern, func(t *testing.T) {
			p, fold, err := compileRequestRule(tc.pattern)
			if err != nil {
				t.Fatal(err)
			}
			for _, ua := range tc.match {
				if !matchesRule(p, ruleInput(ua, fold)) {
					t.Errorf("did not match %q", ua)
				}
			}
			for _, ua := range tc.miss {
				if matchesRule(p, ruleInput(ua, fold)) {
					t.Errorf("unexpected match %q", ua)
				}
			}
		})
	}
}

func TestLinearRulePriority(t *testing.T) {
	for _, tc := range []struct{ pattern, ua, want string }{
		{`^a{01}$`, "a", "singbox"},
		{`^a{01}$`, "aa", "mihomo"},
		{`[z-a]`, "a", "mihomo"},
		{`(a)\1`, "aa", "mihomo"},
		{`\1(a)`, "a", "mihomo"},
		{`(?<g>x)\k<g>`, "xx", "mihomo"},
		{`(?<g>x)\k<other>`, "x", "mihomo"},
		{`(?=x)`, "x", "mihomo"},
		{`a{17}`, "a", "mihomo"},
		{`(?:a{4}){5}`, "a", "mihomo"},
		{`(?:(?:a{16}){16}){16}`, "Happ/1", "mihomo"},
		{`^(?:(?:(?:a{16}){16}){16}){0}Happ/`, "Happ/1", "singbox"},
		{`^(?:(?:(?:a{16}){16}){16}){0}Happ/`, "Clash/1", "mihomo"},
		{`^(?:a{17}){0}Happ/`, "Happ/1", "mihomo"},
		{`^(?<V8Count0>q){2,3}?$`, "qqq", "singbox"},
		{`^(?:a{2}|b{1,2}){2}$`, "aabb", "singbox"},
		{`a{2}+`, "aa", "mihomo"},
		{`a{2}{3}`, "aaaaaa", "mihomo"},
		{`^(?:(?:(?:(?:a{16})+)+)+)*$`, "", "singbox"},
		{`^(?:(?:(?:(?:(?:a?)+)+)+)+)+$`, "a", "mihomo"},
		{`(?:a?){16,}`, "a", "mihomo"},
		{`a{9,02}`, "a", "mihomo"},
		{`^+`, "a", "mihomo"},
		{`(a`, "a", "mihomo"},
		{`*a`, "a", "mihomo"},
		{`(?<=a)b`, "ab", "unavailable"},
	} {
		t.Run(tc.pattern+"/"+tc.ua, func(t *testing.T) {
			policy := &snapshot.RequestPolicy{Rules: []snapshot.RequestRule{
				{Pattern: tc.pattern, Format: "singbox"}, {Pattern: ".*", Format: "mihomo"},
			}}
			got := ""
			for _, rule := range indexRequestRules(policy) {
				if rule.unavailable {
					got = "unavailable"
					break
				}
				if matchesRule(rule.program, ruleInput(tc.ua, rule.fold)) {
					got = rule.format
					break
				}
			}
			if got != tc.want {
				t.Errorf("selected %q, want %q", got, tc.want)
			}
		})
	}
}

func TestLinearRuleCodeUnitsAndBoundaries(t *testing.T) {
	p, fold, err := compileRequestRule(`(?i)\ud83d$`)
	if err != nil {
		t.Fatal(err)
	}
	// JS slices the first 256 UTF-16 units before it folds the input. A pair
	// cut in half at this boundary remains a lone high surrogate.
	if !matchesRule(p, ruleInput(strings.Repeat("A", 255)+"😀", fold)) {
		t.Fatal("lost high surrogate")
	}
	for _, pattern := range []string{`(?<!x)y`, `(?<α>x)`} {
		if _, _, err := compileRequestRule(pattern); !errors.Is(err, ErrRuleUnavailable) {
			t.Fatalf("%q: %v", pattern, err)
		}
	}
}

func TestZeroCopiesDoNotExpandDeadAtoms(t *testing.T) {
	const ua = "Happ/1"
	pattern := "a"
	for range 12 {
		pattern = "(?:" + pattern + "){16}"
	}
	large, fold, err := compileRequestRule("^(?:" + pattern + "){0}Happ/")
	if err != nil {
		t.Fatal(err)
	}
	small, _, err := compileRequestRule("^Happ/")
	if err != nil {
		t.Fatal(err)
	}
	if !matchesRule(large, ruleInput(ua, fold)) || len(large.Inst) != len(small.Inst) {
		t.Fatalf("elided repetitions changed the program: %d instructions; want %d", len(large.Inst), len(small.Inst))
	}
}
