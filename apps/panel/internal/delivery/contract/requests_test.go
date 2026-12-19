package contract

import "testing"

// The seeded rules are case-blind, (?i)happ: the pattern and the User-Agent are both
// folded, escapes kept (linear-regex.ts).
func TestARuleIsCompiledAsTheOldEngineDid(t *testing.T) {
	re, fold, ok := compileRule(`(?i)^Happ\D+\p{Lu}`)
	if !ok || !fold || re.String() != `^happ\D+\p{Lu}` {
		t.Fatalf("got %v %v %v", re, fold, ok)
	}
	if _, _, ok := compileRule(`(a)\1`); ok {
		t.Fatal("a backreference compiled")
	}
	re, fold, _ = compileRule(`(?ms)^a.b$`)
	if fold || !re.MatchString("x\na\nb") {
		t.Fatalf("m and s did not pass: %v", re)
	}
}

// Бк-167, the JS and RE2 grammars part. The judge of a User-Agent rule is the
// engine that matches it, and on Go that is RE2: a rule RE2 refuses is not served,
// as the old code did not serve one V8's linear engine refused. Each pattern below
// was run on both engines (node 24 with the linear flag, go1.27.3, 10.11).
func TestARuleIsJudgedByRE2NotByJavaScript(t *testing.T) {
	// The linear engine compiles these, RE2 does not: on Go they are not served.
	for _, p := range []string{`[^]x`, "\\" + "u0041", `\cJ`, `(?<=a)b`} {
		if _, _, ok := compileRule(p); ok {
			t.Errorf("%q: JavaScript only, served on Go", p)
		}
	}
	// RE2 compiles these, JavaScript refuses them: the old save refused them, so no
	// stored rule has them; on Go they would be served.
	for _, p := range []string{`(?P<n>a)`, `(?U)a+`} {
		if _, _, ok := compileRule(p); !ok {
			t.Errorf("%q: RE2 compiles it, Go refused", p)
		}
	}
	// Both compile, the meaning differs: JavaScript reads \z as the letter z, RE2
	// as the end of input. A save cannot see this one, only a match can.
	re, _, _ := compileRule(`ab\z`)
	if re.MatchString("abz") || !re.MatchString("xab") {
		t.Errorf(`ab\z on RE2 is the end of input: %v`, re)
	}
}
