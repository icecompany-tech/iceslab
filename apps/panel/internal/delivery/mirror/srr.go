package mirror

import (
	"errors"
	"fmt"
	"regexp/syntax"
	"unicode/utf16"

	"golang.org/x/text/cases"
	"golang.org/x/text/language"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/snapshot"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/jsregexp"
)

// A rule outside the verified JS/RE2 intersection stays in its priority slot.
// Passing it over could silently hand the client another rule's template.
var ErrRuleUnavailable = jsregexp.ErrRuleUnavailable
var errInvalidPattern = jsregexp.ErrInvalidPattern
var errNotLinear = jsregexp.ErrNotLinear

type requestRule struct {
	program     *ruleProgram
	fold        bool
	unavailable bool
	format      string
	template    string
}

func indexRequestRules(p *snapshot.RequestPolicy) []requestRule {
	if p == nil {
		return nil
	}
	result := make([]requestRule, 0, len(p.Rules))
	for _, r := range p.Rules {
		rr := requestRule{format: r.Format, unavailable: r.Unavailable}
		if r.TemplateName != nil {
			rr.template = *r.TemplateName
		}
		if !rr.unavailable {
			var err error
			rr.program, rr.fold, err = compileRequestRule(r.Pattern)
			if errors.Is(err, errInvalidPattern) {
				continue
			}
			rr.unavailable = err != nil
		}
		result = append(result, rr)
	}
	return result
}

func compileRequestRule(pattern string) (*ruleProgram, bool, error) {
	tree, fold, err := jsregexp.LinearTree(pattern)
	if err != nil {
		return nil, false, fmt.Errorf("linear rule tree: %w", err)
	}
	program, err := compileRuleProgram(tree)
	if err != nil {
		return nil, false, ErrRuleUnavailable
	}
	return program, fold, nil
}

func ruleInput(ua string, fold bool) []rune {
	units := make([]uint16, 0, 256)
	for _, r := range ua {
		units = utf16.AppendRune(units, r)
		if len(units) >= 256 {
			units = units[:256]
			break
		}
	}
	if fold {
		// Preserve the high surrogate if JS slice split a pair. Case mapping
		// of the rest uses the default Unicode locale (including final sigma).
		end := len(units)
		if end > 0 && units[end-1] >= 0xd800 && units[end-1] <= 0xdbff {
			end--
		}
		lower := cases.Lower(language.Und).String(string(utf16.Decode(units[:end])))
		units = append(utf16.Encode([]rune(lower)), units[end:]...)
	}
	out := make([]rune, len(units))
	for i, x := range units {
		out[i] = jsregexp.CodeUnit(rune(x))
	}
	return out
}

type ruleProgram struct {
	*syntax.Prog
	assertions map[uint32]ruleAssertion
}

type ruleAssertion struct {
	program  *ruleProgram
	negative bool
}

// Compile each lookbehind once. Its capture instruction checks the positions at
// which a match of its own program ends. Nested predicates use the same rule.
func compileRuleProgram(tree *syntax.Regexp) (*ruleProgram, error) {
	p := &ruleProgram{}
	var extract func(*syntax.Regexp) error
	extract = func(re *syntax.Regexp) error {
		if re.Op == syntax.OpCapture && (re.Name == "V8Behind" || re.Name == "V8NotBehind") {
			child, err := compileRuleProgram(re.Sub[0])
			if err != nil {
				return err
			}
			if p.assertions == nil {
				p.assertions = make(map[uint32]ruleAssertion)
			}
			p.assertions[uint32(re.Cap*2)] = ruleAssertion{program: child, negative: re.Name == "V8NotBehind"}
			re.Sub[0] = &syntax.Regexp{Op: syntax.OpEmptyMatch}
			return nil
		}
		for _, sub := range re.Sub {
			if err := extract(sub); err != nil {
				return err
			}
		}
		return nil
	}
	if err := extract(tree); err != nil {
		return nil, err
	}
	var err error
	p.Prog, err = syntax.Compile(tree.Simplify())
	if err != nil {
		return nil, fmt.Errorf("compile rule program: %w", err)
	}
	return p, nil
}

func jsLineBreak(r rune) bool { return r == '\r' || r == '\n' || r == 0x2028 || r == 0x2029 }

// Execute the RE2 program with ECMAScript's four multiline terminators.
// Each instruction is visited at most once per position, including epsilon
// cycles. Rule order never depends on capture or greedy matching.
func matchesRule(p *ruleProgram, input []rune) bool {
	return runRule(p, input, nil)
}

func runRule(p *ruleProgram, input []rune, endAt []bool) bool {
	var predicates map[uint32][]bool
	if len(p.assertions) > 0 {
		predicates = make(map[uint32][]bool, len(p.assertions))
		for capture, assertion := range p.assertions {
			ends := make([]bool, len(input)+1)
			runRule(assertion.program, input, ends)
			if assertion.negative {
				for pos := range ends {
					ends[pos] = !ends[pos]
				}
			}
			predicates[capture] = ends
		}
	}
	pending := make([]uint32, 0, len(p.Inst))
	next := make([]uint32, 0, len(p.Inst))
	visited := make([]int, len(p.Inst))
	prev := rune(-1)
	for pos := 0; pos <= len(input); pos++ {
		current := rune(-1)
		if pos < len(input) {
			current = input[pos]
		}
		context := syntax.EmptyOpContext(prev, current)
		if jsLineBreak(prev) {
			context |= syntax.EmptyBeginLine
		}
		if jsLineBreak(current) {
			context |= syntax.EmptyEndLine
		}
		pending = append(pending, uint32(p.Start))
		for len(pending) > 0 {
			n := pending[len(pending)-1]
			pending = pending[:len(pending)-1]
			if visited[n] == pos+1 {
				continue
			}
			visited[n] = pos + 1
			inst := &p.Inst[n]
			switch inst.Op {
			case syntax.InstFail:
				continue
			case syntax.InstMatch:
				if endAt == nil {
					return true
				}
				endAt[pos] = true
			case syntax.InstAlt, syntax.InstAltMatch:
				pending = append(pending, inst.Out, inst.Arg)
			case syntax.InstCapture:
				if ends := predicates[inst.Arg]; ends == nil || ends[pos] {
					pending = append(pending, inst.Out)
				}
			case syntax.InstNop:
				pending = append(pending, inst.Out)
			case syntax.InstEmptyWidth:
				if syntax.EmptyOp(inst.Arg)&context == syntax.EmptyOp(inst.Arg) {
					pending = append(pending, inst.Out)
				}
			case syntax.InstRune, syntax.InstRune1, syntax.InstRuneAny, syntax.InstRuneAnyNotNL:
				if current >= 0 && inst.MatchRune(current) {
					next = append(next, inst.Out)
				}
			}
		}
		pending, next = next, pending[:0]
		prev = current
	}
	return false
}
