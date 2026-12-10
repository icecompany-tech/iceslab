// Package jsregexp parses ECMAScript patterns used by the operator API.
package jsregexp

import (
	"errors"
	"fmt"
	"regexp"
	"regexp/syntax"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf16"

	"golang.org/x/text/cases"
	"golang.org/x/text/language"
)

var ErrRuleUnavailable = errors.New("User-Agent rule requires the authoritative matcher")
var ErrInvalidPattern = errors.New("invalid stored User-Agent pattern")
var ErrNotLinear = fmt.Errorf("not accepted by the linear matcher: %w", ErrInvalidPattern)

var flagsPrefix = regexp.MustCompile(`^\(\?([imsux]+)\)`)
var repeatPrefix = regexp.MustCompile(`^\{([0-9]+)(?:,([0-9]*))?\}`)

// LinearTree checks V8 linear-engine limits and returns the tree for the native matcher.
func LinearTree(pattern string) (*syntax.Regexp, bool, error) {
	flags := ""
	if prefix := flagsPrefix.FindStringSubmatch(pattern); prefix != nil {
		flags = prefix[1]
		pattern = pattern[len(prefix[0]):]
	}
	fold := strings.Contains(flags, "i")
	// Fastify removes only the first i and passes every m/s to RegExp.
	if strings.Count(flags, "i") > 1 || strings.Count(flags, "m") > 1 || strings.Count(flags, "s") > 1 {
		return nil, false, ErrInvalidPattern
	}
	tree, repeats, err := parse(pattern, fold, strings.Contains(flags, "s"), strings.Contains(flags, "m"))
	if err != nil {
		return nil, false, err
	}
	shape := linearShape(tree, repeats.bounds)
	if shape.rejected || shape.copies > 16 {
		return nil, false, ErrNotLinear
	}
	return tree, fold, nil
}

// Valid reports whether a flagless ECMAScript RegExp constructor accepts the
// syntax. This path does not execute the operator's expression.
func Valid(pattern string) bool {
	_, _, err := parse(pattern, false, false, false)
	return err == nil
}

func parse(pattern string, fold, dotAll, multiline bool) (*syntax.Regexp, ruleRepeats, error) {
	var repeats ruleRepeats
	source, err := translatePattern(pattern, fold, dotAll, &repeats)
	if err != nil {
		return nil, repeats, err
	}
	mode := syntax.Perl
	if multiline {
		mode &^= syntax.OneLine
	}
	tree, err := syntax.Parse(source, mode)
	if err != nil {
		var parse *syntax.Error
		if errors.As(err, &parse) {
			if parse.Code == syntax.ErrMissingRepeatArgument || parse.Code == syntax.ErrInvalidRepeatOp || parse.Code == syntax.ErrInvalidCharRange {
				return nil, repeats, ErrInvalidPattern
			}
		}
		return nil, repeats, ErrRuleUnavailable
	}
	return tree, repeats, nil
}

type ruleShape struct {
	nullable, emptyOnly bool
	copies              int
	rejected            bool
}

// Match V8's RegExpBuilder::AddQuantifierToAtom and the experimental
// compiler's CanBeHandledVisitor, before Go simplifies the expression.
// Copies are the maximum nested replication factor. A surrounding {0}
// cancels replication, but does not lift a quantifier's own maximum of 16.
func linearShape(re *syntax.Regexp, bounds []ruleBounds) ruleShape {
	if re.Op == syntax.OpCapture && strings.HasPrefix(re.Name, "V8Count") {
		// User capture names were stripped. Only our own tags reach here.
		index, _ := strconv.Atoi(re.Name[len("V8Count"):])
		q := bounds[index]
		re.Op, re.Min, re.Max = syntax.OpRepeat, q.minimum, q.maximum
		re.Name, re.Cap = "", 0
	}
	empty := ruleShape{nullable: true, emptyOnly: true, copies: 1}
	switch re.Op {
	case syntax.OpCapture:
		switch re.Name {
		case "V8Behind", "V8NotBehind":
			withCaptures := containsRuleCapture(re.Sub[0])
			child := linearShape(re.Sub[0], bounds)
			empty.rejected, empty.copies = withCaptures || child.rejected, child.copies
			return empty
		case "V8IgnoreCase":
			child := linearShape(re.Sub[0], bounds)
			child.rejected = true
			return child
		case "V8Lookahead":
			empty.rejected = true
			return empty
		case "V8Backref":
			return ruleShape{nullable: true, copies: 1, rejected: true}
		}
		return linearShape(re.Sub[0], bounds)
	case syntax.OpEmptyMatch, syntax.OpBeginLine, syntax.OpEndLine, syntax.OpBeginText,
		syntax.OpEndText, syntax.OpWordBoundary, syntax.OpNoWordBoundary:
		return empty
	case syntax.OpConcat, syntax.OpAlternate:
		shape := ruleShape{emptyOnly: true, nullable: re.Op == syntax.OpConcat, copies: 1}
		for _, sub := range re.Sub {
			child := linearShape(sub, bounds)
			shape.copies = max(shape.copies, child.copies)
			shape.rejected = shape.rejected || child.rejected
			shape.emptyOnly = shape.emptyOnly && child.emptyOnly
			if re.Op == syntax.OpConcat {
				shape.nullable = shape.nullable && child.nullable
			} else {
				shape.nullable = shape.nullable || child.nullable
			}
		}
		return shape
	case syntax.OpStar, syntax.OpPlus, syntax.OpQuest, syntax.OpRepeat:
		minimum, maximum := re.Min, re.Max
		switch {
		case re.Op == syntax.OpStar:
			minimum, maximum = 0, -1
		case re.Op == syntax.OpPlus:
			minimum, maximum = 1, -1
		case re.Op == syntax.OpQuest:
			minimum, maximum = 0, 1
		}
		child := linearShape(re.Sub[0], bounds)
		if child.emptyOnly {
			if minimum == 0 {
				*re = syntax.Regexp{Op: syntax.OpEmptyMatch}
				return empty
			}
			*re = *re.Sub[0]
			return child
		}
		if maximum == 0 {
			// Analyze the original subtree above, then erase it before
			// Simplify can expand repetitions whose ambient factor is zero.
			*re = syntax.Regexp{Op: syntax.OpEmptyMatch}
		}
		factor := maximum
		if maximum < 0 {
			factor = minimum
			if minimum == 0 || child.nullable {
				factor++
			}
		}
		return ruleShape{
			nullable: minimum == 0 || child.nullable, emptyOnly: maximum == 0,
			copies:   min(17, child.copies*factor),
			rejected: child.rejected || minimum > 16 || maximum > 16,
		}
	case syntax.OpNoMatch, syntax.OpLiteral, syntax.OpCharClass, syntax.OpAnyCharNotNL, syntax.OpAnyChar:
		return ruleShape{copies: 1}
	}
	return ruleShape{rejected: true}
}

// V8's l flag has no u flag. Match a rune per UTF-16 code unit, using a
// monotone mapping across the surrogate range so character ranges still work.
func CodeUnit(r rune) rune {
	if r >= 0xd800 {
		return r + 0x800
	}
	return r
}

const jsSpaces = `\x09-\x0d\x20\xa0\x{1680}\x{2000}-\x{200a}\x{2028}\x{2029}\x{202f}\x{205f}\x{3000}\x{106ff}`

type ruleCapture struct {
	start, end int
}

type captureLayout struct {
	groups   []ruleCapture // Group numbers start at one.
	names    map[string][]int
	closes   map[int]int // Group opening at each closing parenthesis.
	namedEnd map[int]int // Position of '>' at a named capture opening.
}

// Decode identifier escapes before comparing group names. ECMAScript uses
// Unicode ID_Start / ID_Continue without Unicode normalization.
func groupName(src []rune) (string, bool) {
	units := make([]uint16, 0, len(src))
	for i := 0; i < len(src); i++ {
		r := src[i]
		if r != '\\' {
			if r >= 0xe000 {
				r -= 0x800
			}
			units = append(units, uint16(r))
			continue
		}
		if i+2 >= len(src) || src[i+1] != 'u' {
			return "", false
		}
		start, end := i+2, i+6
		braced := src[start] == '{'
		if braced {
			start++
			end = start
			for end < len(src) && src[end] != '}' {
				end++
			}
			if end == len(src) {
				return "", false
			}
		} else if end > len(src) {
			return "", false
		}
		value, err := strconv.ParseUint(string(src[start:end]), 16, 32)
		if err != nil || value > unicode.MaxRune {
			return "", false
		}
		if value <= 0xffff {
			units = append(units, uint16(value))
		} else {
			units = utf16.AppendRune(units, rune(value))
		}
		i = end - 1
		if braced {
			i++
		}
	}
	runes := utf16.Decode(units)
	if len(runes) == 0 {
		return "", false
	}
	for i, r := range runes {
		start := r == '$' || r == '_' || unicode.IsLetter(r) || unicode.Is(unicode.Nl, r) || unicode.Is(unicode.Other_ID_Start, r)
		if start {
			continue
		}
		continuation := r == '\u200c' || r == '\u200d' || unicode.In(r, unicode.Mn, unicode.Mc, unicode.Nd, unicode.Pc, unicode.Other_ID_Continue)
		if i == 0 || !continuation {
			return "", false
		}
	}
	return string(runes), true
}

// Capture numbers include groups to the right of an escape. V8 turns a
// reference to an enclosing capture into an empty atom at parse time.
func readCaptures(src []rune) (captureLayout, error) {
	layout := captureLayout{groups: []ruleCapture{{}}, names: map[string][]int{}, namedEnd: map[int]int{}, closes: map[int]int{}}
	// A previous alternative cannot participate in the current branch. V8
	// checks duplicate names when closing a group, while these ranges are live.
	type groupFrame struct {
		start, number, first, inactiveUntil int
		name                                string
	}
	stack := []groupFrame{{start: -1, first: 1}}
	inClass := false
	for i := 0; i < len(src); i++ {
		switch src[i] {
		case '\\':
			i++
		case ']':
			inClass = false
		case '[':
			inClass = true
		case '(':
			if inClass {
				continue
			}
			start, group := i, 0
			var name string
			if i+1 == len(src) || src[i+1] != '?' {
				group = len(layout.groups)
			} else if i+3 < len(src) && src[i+2] == '<' && src[i+3] != '=' && src[i+3] != '!' {
				end := i + 3
				for end < len(src) && src[end] != '>' {
					end++
				}
				if end == len(src) {
					return layout, ErrInvalidPattern
				}
				var valid bool
				name, valid = groupName(src[i+3 : end])
				if !valid {
					return layout, ErrInvalidPattern
				}
				group = len(layout.groups)
				layout.namedEnd[i] = end
				i = end
			}
			if group != 0 {
				layout.groups = append(layout.groups, ruleCapture{start: start})
			}
			stack = append(stack, groupFrame{start: start, number: group, name: name, first: len(layout.groups)})
		case '|':
			if !inClass {
				stack[len(stack)-1].inactiveUntil = len(layout.groups)
			}
		case ')':
			if inClass {
				continue
			}
			if len(stack) == 1 {
				return layout, ErrInvalidPattern
			}
			open := stack[len(stack)-1]
			if open.name != "" {
				for _, prior := range layout.names[open.name] {
					active := true
					for _, frame := range stack {
						if prior >= frame.first && prior < frame.inactiveUntil {
							active = false
							break
						}
					}
					if active {
						return layout, ErrInvalidPattern
					}
				}
				layout.names[open.name] = append(layout.names[open.name], open.number)
			}
			stack = stack[:len(stack)-1]
			layout.closes[i] = open.start
			if open.number != 0 {
				layout.groups[open.number].end = i
			}
		}
	}
	if inClass || len(stack) != 1 {
		return layout, ErrInvalidPattern
	}
	return layout, nil
}

func (c captureLayout) reference(pos, group int) string {
	span := c.groups[group]
	if span.start < pos && pos < span.end {
		return "(?:)"
	}
	return "(?P<V8Backref>.)"
}

func asciiDigit(r rune) bool { return r >= '0' && r <= '9' }

// Decimal escapes inside classes never refer to a capture. Without a
// corresponding capture outside a class, Annex B consumes up to three
// octal digits but never a value greater than 255. 8 and 9 are literal.
func legacyDigit(src []rune, start int) (rune, int) {
	first := src[start]
	if first >= '8' {
		return first, start
	}
	n := first - '0'
	end := start
	for end+1 < len(src) && end < start+2 && n < 32 && src[end+1] >= '0' && src[end+1] <= '7' {
		end++
		n = n*8 + src[end] - '0'
	}
	return n, end
}

func hexUnit(r rune) string { return "\\x{" + strconv.FormatInt(int64(r), 16) + "}" }

// The result is in the mapped UTF-16 alphabet, including literal surrogates.
// The input has already been mapped by patternUnits.
func escapeUnit(src []rune, i int, inClass bool) (rune, int) {
	v := src[i]
	switch v {
	case 'n':
		return '\n', i
	case 'r':
		return '\r', i
	case 't':
		return '\t', i
	case 'f':
		return '\f', i
	case 'v':
		return '\v', i
	case 'b':
		return '\b', i
	case 'c':
		if i+1 < len(src) {
			next := src[i+1]
			if next >= 'A' && next <= 'Z' || next >= 'a' && next <= 'z' ||
				inClass && (asciiDigit(next) || next == '_') {
				return next & 31, i + 1
			}
		}
		// A malformed legacy control escape starts with a literal backslash.
		return '\\', i - 1
	case 'u', 'x':
		n := 2
		if v == 'u' {
			n = 4
		}
		if i+n < len(src) {
			if value, err := strconv.ParseUint(string(src[i+1:i+1+n]), 16, 16); err == nil {
				return CodeUnit(rune(value)), i + n
			}
		}
	}
	if asciiDigit(v) {
		return legacyDigit(src, i)
	}
	return v, i
}

func patternUnits(pattern string, fold bool) []rune {
	lower := cases.Lower(language.Und)
	units := utf16.Encode([]rune(pattern))
	out := make([]rune, 0, len(units))
	for i := 0; i < len(units); i++ {
		u := rune(units[i])
		if u == '\\' && i+1 < len(units) {
			i++
			escaped := rune(units[i])
			out = append(out, u, CodeUnit(escaped))
			if (escaped == 'p' || escaped == 'P' || escaped == 'u') && i+1 < len(units) && units[i+1] == '{' {
				for end := i + 2; end < len(units); end++ {
					if units[end] == '}' {
						for _, inner := range units[i+1 : end+1] {
							out = append(out, CodeUnit(rune(inner)))
						}
						i = end
						break
					}
				}
			}
		} else if fold && !utf16.IsSurrogate(u) {
			for _, v := range lower.String(string(u)) {
				out = append(out, CodeUnit(v))
			}
		} else {
			out = append(out, CodeUnit(u))
		}
	}
	return out
}

// All class ranges are emitted explicitly, so JavaScript's literal '['
// cannot turn into a POSIX class. RE2 then handles the class union.
type ruleClassAtom struct {
	unit rune
	set  string
}

func (a ruleClassAtom) source() string {
	if a.set != "" {
		return a.set
	}
	return hexUnit(a.unit)
}

// Complement of jsSpaces for a class union containing \S.
const jsNonSpaces = `\x{0}-\x{8}\x{e}-\x{1f}\x{21}-\x{9f}\x{a1}-\x{167f}\x{1681}-\x{1fff}\x{200b}-\x{2027}\x{202a}-\x{202e}\x{2030}-\x{205e}\x{2060}-\x{2fff}\x{3001}-\x{106fe}\x{10700}-\x{10ffff}`

func classAtom(src []rune, i int, hasNames bool) (ruleClassAtom, int, error) {
	if src[i] != '\\' {
		return ruleClassAtom{unit: src[i]}, i, nil
	}
	i++
	if i == len(src) {
		return ruleClassAtom{}, i, ErrInvalidPattern
	}
	switch src[i] {
	case 'd', 'D', 'w', 'W':
		return ruleClassAtom{set: "\\" + string(src[i])}, i, nil
	case 's':
		return ruleClassAtom{set: jsSpaces}, i, nil
	case 'S':
		return ruleClassAtom{set: jsNonSpaces}, i, nil
	case 'k':
		if hasNames {
			return ruleClassAtom{}, i, ErrInvalidPattern
		}
	}
	value, end := escapeUnit(src, i, true)
	return ruleClassAtom{unit: value}, end, nil
}

func translateClass(src []rune, start int, hasNames bool) (string, int, error) {
	i := start + 1
	negated := i < len(src) && src[i] == '^'
	if negated {
		i++
	}
	if i < len(src) && src[i] == ']' {
		if negated {
			return "(?s:.)", i, nil
		}
		// Outside the mapped alphabet. Still an atom with min_match=1.
		return "\\x{10ffff}", i, nil
	}
	var b strings.Builder
	b.WriteByte('[')
	if negated {
		b.WriteByte('^')
	}
	for i < len(src) && src[i] != ']' {
		left, end, err := classAtom(src, i, hasNames)
		if err != nil {
			return "", end, err
		}
		i = end + 1
		b.WriteString(left.source())
		if i >= len(src) || src[i] != '-' || i+1 >= len(src) || src[i+1] == ']' {
			continue
		}
		right, end, err := classAtom(src, i+1, hasNames)
		if err != nil {
			return "", end, err
		}
		if left.set != "" || right.set != "" {
			// Without u, a range with a class escape on either side is
			// three class terms, including a literal hyphen (Annex B).
			b.WriteString("\\x2d")
		} else {
			if left.unit > right.unit {
				return "", end, ErrInvalidPattern
			}
			b.WriteByte('-')
		}
		b.WriteString(right.source())
		i = end + 1
	}
	if i == len(src) {
		return "", i, ErrInvalidPattern
	}
	b.WriteByte(']')
	return b.String(), i, nil
}

type ruleBounds struct {
	minimum, maximum int
}

// regexp/syntax enforces its own nested repetition limit while parsing.
// Preserve a counted atom as a tagged capture until linearShape can apply
// V8's limit with its actual enclosing factors, including a surrounding {0}.
type ruleRepeats struct {
	bounds []ruleBounds
	openAt map[int]int // byte offset in the translated source -> bounds index
}

func (r *ruleRepeats) add(start int, q ruleBounds) {
	if r.openAt == nil {
		r.openAt = make(map[int]int)
	}
	r.openAt[start] = len(r.bounds)
	r.bounds = append(r.bounds, q)
}

func (r *ruleRepeats) source(text string) string {
	if len(r.bounds) == 0 {
		return text
	}
	var b strings.Builder
	for pos, ch := range text {
		if index, ok := r.openAt[pos]; ok {
			b.WriteString("(?P<V8Count" + strconv.Itoa(index) + ">")
		}
		b.WriteRune(ch)
	}
	return b.String()
}

// 17 distinguishes a rejected count from any supported count. An empty-only
// atom may cause the whole quantifier to be discarded by the V8 parser.
func repeatBounds(match []string) (ruleBounds, error) {
	const infinity = 1<<31 - 1
	count := func(text string) int {
		value := 0
		for _, digit := range text {
			if value > (infinity-int(digit-'0'))/10 {
				return infinity
			}
			value = value*10 + int(digit-'0')
		}
		return value
	}
	lo := count(match[1])
	hi := lo
	if strings.Contains(match[0], ",") {
		hi = infinity
		if match[2] != "" {
			hi = count(match[2])
		}
	}
	if hi < lo {
		return ruleBounds{}, ErrInvalidPattern
	}
	maximum := min(17, hi)
	if hi == infinity {
		maximum = -1
	}
	return ruleBounds{minimum: min(17, lo), maximum: maximum}, nil
}

// Dot is translated explicitly for ECMAScript line breaks. The m flag is
// scoped in the RE2 syntax tree. An enabled local i is refused by V8's l engine.
func ruleFlags(src []rune, start int, dotAll bool) (int, string, bool, bool, error) {
	seen := map[rune]bool{}
	enable := true
	mode := "(?:"
	ignore := false
	for i := start; i < len(src); i++ {
		switch flag := src[i]; flag {
		case ':':
			if len(seen) == 0 {
				return i, "", false, false, ErrInvalidPattern
			}
			return i, mode, dotAll, ignore, nil
		case '-':
			if !enable {
				return i, "", false, false, ErrInvalidPattern
			}
			enable = false
		case 'm', 'i', 's':
			if seen[flag] {
				return i, "", false, false, ErrInvalidPattern
			}
			seen[flag] = true
			switch flag {
			case 's':
				dotAll = enable
			case 'm':
				mode = "(?m:"
				if !enable {
					mode = "(?-m:"
				}
			case 'i':
				ignore = enable
			}
		default:
			return i, "", false, false, ErrInvalidPattern
		}
	}
	return len(src), "", false, false, ErrInvalidPattern
}

func translatePattern(pattern string, fold, dotAll bool, repeats *ruleRepeats) (string, error) {
	src := patternUnits(pattern, fold)
	layout, err := readCaptures(src)
	if err != nil {
		return "", err
	}
	var out strings.Builder
	atom := -1
	type groupState struct {
		atom           int
		dotAll, scoped bool
	}
	var groupStarts []groupState
	for i := 0; i < len(src); i++ {
		previous := atom
		atom = out.Len()
		ch := src[i]
		switch ch {
		case '\\':
			i++
			if i == len(src) {
				return "", ErrInvalidPattern
			}
			v := src[i]
			switch v {
			case 'd', 'D', 'w', 'W':
				out.WriteRune('\\')
				out.WriteRune(v)
			case 's':
				out.WriteString("[" + jsSpaces + "]")
			case 'S':
				out.WriteString("[^" + jsSpaces + "]")
			case 'b', 'B':
				atom = -1
				out.WriteRune('\\')
				out.WriteRune(v)
			case 'k':
				if len(layout.names) == 0 {
					out.WriteString("k")
					continue
				}
				if i+1 == len(src) || src[i+1] != '<' {
					return "", ErrInvalidPattern
				}
				end := i + 2
				for end < len(src) && src[end] != '>' {
					end++
				}
				if end == len(src) {
					return "", ErrInvalidPattern
				}
				name, valid := groupName(src[i+2 : end])
				groups := layout.names[name]
				if !valid || len(groups) == 0 {
					return "", ErrInvalidPattern
				}
				ref := "(?P<V8Backref>.)"
				for _, group := range groups {
					ref = layout.reference(i, group)
					if ref == "(?:)" {
						break
					}
				}
				out.WriteString(ref)
				i = end
			default:
				if v >= '1' && v <= '9' {
					end, group := i, 0
					for end < len(src) && asciiDigit(src[end]) {
						// Once the number exceeds the capture count this
						// cannot be a reference, no matter how many digits follow.
						if group >= len(layout.groups) {
							break
						}
						group = group*10 + int(src[end]-'0')
						end++
					}
					if group < len(layout.groups) {
						out.WriteString(layout.reference(i, group))
						i = end - 1
						continue
					}
				}
				value, end := escapeUnit(src, i, false)
				out.WriteString(hexUnit(value))
				i = end
			}
		case '[':
			class, end, err := translateClass(src, i, len(layout.names) > 0)
			if err != nil {
				return "", err
			}
			out.WriteString(class)
			i = end
		case '(':
			_, named := layout.namedEnd[i]
			realCapture := named || i+1 >= len(src) || src[i+1] != '?'
			groupStarts = append(groupStarts, groupState{atom: atom, dotAll: dotAll})
			atom = -1
			if end, ok := layout.namedEnd[i]; ok {
				i = end
			} else if i+1 < len(src) && src[i+1] == '?' {
				if i+2 >= len(src) {
					return "", ErrInvalidPattern
				}
				switch src[i+2] {
				case ':':
					i += 2
				case '=', '!':
					out.WriteString("(?P<V8Lookahead>")
					i += 2
					continue
				case '<':
					if i+3 >= len(src) || (src[i+3] != '=' && src[i+3] != '!') {
						return "", ErrInvalidPattern
					}
					if src[i+3] == '!' {
						out.WriteString("(?P<V8NotBehind>")
					} else {
						out.WriteString("(?P<V8Behind>")
					}
					i += 3
					continue
				default:
					end, scoped, nextDot, ignore, err := ruleFlags(src, i+2, dotAll)
					if err != nil {
						return "", err
					}
					groupStarts[len(groupStarts)-1].scoped = true
					out.WriteString(scoped)
					if ignore {
						out.WriteString("(?P<V8IgnoreCase>")
					} else {
						out.WriteRune('(')
					}
					dotAll, i = nextDot, end
					continue
				}
			}
			// Keep even non-capturing group boundaries in Go's parse tree.
			// RE2 otherwise simplifies nested equal quantifiers before the
			// V8 replication and nullable analysis has inspected them.
			if realCapture {
				out.WriteString("(?P<V8Capture>")
			} else {
				out.WriteRune('(')
			}
		case ')':
			// readCaptures already checked group balance before translation.
			group := groupStarts[len(groupStarts)-1]
			atom, dotAll = group.atom, group.dotAll
			groupStarts = groupStarts[:len(groupStarts)-1]
			if group.scoped {
				out.WriteRune(')')
			}
			open := layout.closes[i]
			if open+3 < i && src[open+1] == '?' && src[open+2] == '<' && (src[open+3] == '=' || src[open+3] == '!') {
				atom = -1 // ECMAScript does not allow a quantifier directly after lookbehind.
			}
			out.WriteRune(ch)
		case '.':
			if dotAll {
				out.WriteString("(?s:.)")
			} else {
				out.WriteString("[^\\n\\r\\x{2028}\\x{2029}]")
			}
		case '{':
			match := repeatPrefix.FindStringSubmatch(string(src[i:]))
			if match == nil {
				out.WriteString("\\{")
				continue
			}
			if previous < 0 {
				return "", ErrInvalidPattern
			}
			q, err := repeatBounds(match)
			if err != nil {
				return "", err
			}
			repeats.add(previous, q)
			out.WriteByte(')')
			i += len(match[0]) - 1
			if i+1 < len(src) && src[i+1] == '?' {
				i++
			} // Greed does not affect .test().
			atom = -1
		case '*', '+', '?':
			if previous < 0 {
				return "", ErrInvalidPattern
			}
			out.WriteRune(ch)
			if i+1 < len(src) && src[i+1] == '?' {
				i++
			}
			atom = -1
		case '^', '$', '|':
			atom = -1
			out.WriteRune(ch)
		default:
			out.WriteRune(ch)
		}
	}
	return repeats.source(out.String()), nil
}

func containsRuleCapture(tree *syntax.Regexp) bool {
	if tree.Op == syntax.OpCapture && tree.Name == "V8Capture" {
		return true
	}
	for _, child := range tree.Sub {
		if containsRuleCapture(child) {
			return true
		}
	}
	return false
}
