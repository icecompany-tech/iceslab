package mirror

import (
	"errors"
	"regexp"
	"regexp/syntax"
	"strconv"
	"strings"
	"unicode/utf16"

	"golang.org/x/text/cases"
	"golang.org/x/text/language"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/snapshot"
)

// A rule outside the verified JS/RE2 intersection stays in its priority slot.
// Passing it over could silently hand the client another rule's template.
var ErrRuleUnavailable = errors.New("User-Agent rule requires the authoritative matcher")
var errInvalidPattern = errors.New("invalid stored User-Agent pattern")

type requestRule struct {
	program     *syntax.Prog
	fold        bool
	unavailable bool
	format      string
	template    string
}

var flagsPrefix = regexp.MustCompile(`^\(\?([imsux]+)\)`)
var repeatPrefix = regexp.MustCompile(`^\{([0-9]+)(?:,([0-9]*))?\}`)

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

func compileRequestRule(pattern string) (*syntax.Prog, bool, error) {
	flags := ""
	if prefix := flagsPrefix.FindStringSubmatch(pattern); prefix != nil {
		flags = prefix[1]
		pattern = pattern[len(prefix[0]):]
	}
	fold := strings.Contains(flags, "i")
	// Fastify removes only the first i and passes every m/s to RegExp.
	if strings.Count(flags, "i") > 1 || strings.Count(flags, "m") > 1 || strings.Count(flags, "s") > 1 {
		return nil, false, errInvalidPattern
	}
	var repeats ruleRepeats
	source, err := translatePattern(pattern, fold, strings.Contains(flags, "s"), &repeats)
	if err != nil {
		return nil, false, err
	}
	mode := syntax.Perl
	if strings.Contains(flags, "m") {
		mode &^= syntax.OneLine
	}
	tree, err := syntax.Parse(source, mode)
	if err != nil {
		var parse *syntax.Error
		if errors.As(err, &parse) {
			switch parse.Code {
			case syntax.ErrMissingRepeatArgument, syntax.ErrInvalidRepeatOp, syntax.ErrInvalidCharRange:
				return nil, false, errInvalidPattern
			}
		}
		return nil, false, ErrRuleUnavailable
	}
	shape := linearShape(tree, repeats.bounds)
	if shape.rejected || shape.copies > 16 {
		return nil, false, errInvalidPattern
	}
	program, err := syntax.Compile(tree.Simplify())
	if err != nil {
		return nil, false, ErrRuleUnavailable
	}
	return program, fold, nil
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
		switch re.Op {
		case syntax.OpStar:
			minimum, maximum = 0, -1
		case syntax.OpPlus:
			minimum, maximum = 1, -1
		case syntax.OpQuest:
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
	default:
		return ruleShape{copies: 1}
	}
}

// V8's l flag has no u flag. Match a rune per UTF-16 code unit, using a
// monotone mapping across the surrogate range so character ranges still work.
func unitRune(r rune) rune {
	if r >= 0xd800 {
		return r + 0x800
	}
	return r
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
		out[i] = unitRune(rune(x))
	}
	return out
}

const jsSpaces = `\x09-\x0d\x20\xa0\x{1680}\x{2000}-\x{200a}\x{2028}\x{2029}\x{202f}\x{205f}\x{3000}\x{106ff}`

type ruleCapture struct {
	start, end int
}

type captureLayout struct {
	groups   []ruleCapture // Group numbers start at one.
	names    map[string]int
	namedEnd map[int]int // Position of '>' at a named capture opening.
}

var asciiGroupName = regexp.MustCompile("^[A-Za-z_$][A-Za-z0-9_$]*$")

// Capture numbers include groups to the right of an escape. V8 turns a
// reference to an enclosing capture into an empty atom at parse time.
func readCaptures(src []rune) (captureLayout, error) {
	layout := captureLayout{groups: []ruleCapture{{}}, names: map[string]int{}, namedEnd: map[int]int{}}
	var stack []int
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
			if i+1 == len(src) || src[i+1] != '?' {
				group = len(layout.groups)
			} else if i+3 < len(src) && src[i+2] == '<' && src[i+3] != '=' && src[i+3] != '!' {
				end := i + 3
				for end < len(src) && src[end] != '>' {
					end++
				}
				if end == len(src) {
					return layout, errInvalidPattern
				}
				name := string(src[i+3 : end])
				// Unicode IdentifierName, escaped identifiers and duplicate
				// names in alternatives need the authoritative parser.
				if !asciiGroupName.MatchString(name) || layout.names[name] != 0 {
					return layout, ErrRuleUnavailable
				}
				group = len(layout.groups)
				layout.names[name], layout.namedEnd[i] = group, end
				i = end
			}
			if group != 0 {
				layout.groups = append(layout.groups, ruleCapture{start: start})
			}
			stack = append(stack, group)
		case ')':
			if inClass {
				continue
			}
			if len(stack) == 0 {
				return layout, errInvalidPattern
			}
			group := stack[len(stack)-1]
			stack = stack[:len(stack)-1]
			if group != 0 {
				layout.groups[group].end = i
			}
		}
	}
	if inClass || len(stack) != 0 {
		return layout, errInvalidPattern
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
				return unitRune(rune(value)), i + n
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
			out = append(out, u, unitRune(escaped))
			if (escaped == 'p' || escaped == 'P' || escaped == 'u') && i+1 < len(units) && units[i+1] == '{' {
				for end := i + 2; end < len(units); end++ {
					if units[end] == '}' {
						for _, inner := range units[i+1 : end+1] {
							out = append(out, unitRune(rune(inner)))
						}
						i = end
						break
					}
				}
			}
		} else if fold && !utf16.IsSurrogate(u) {
			for _, v := range lower.String(string(u)) {
				out = append(out, unitRune(v))
			}
		} else {
			out = append(out, unitRune(u))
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

// The negation of the JS whitespace set, restricted to the mapped alphabet.
// Compiled once to allow \S as one member of a union, e.g. [\S ].
var jsNonSpaces = func() string {
	re, err := syntax.Parse("[^"+jsSpaces+"]", syntax.Perl)
	if err != nil {
		panic(err)
	}
	var b strings.Builder
	for i := 0; i < len(re.Rune); i += 2 {
		b.WriteString(hexUnit(re.Rune[i]))
		if re.Rune[i] != re.Rune[i+1] {
			b.WriteString("-" + hexUnit(re.Rune[i+1]))
		}
	}
	return b.String()
}()

func classAtom(src []rune, i int, hasNames bool) (ruleClassAtom, int, error) {
	if src[i] != '\\' {
		return ruleClassAtom{unit: src[i]}, i, nil
	}
	i++
	if i == len(src) {
		return ruleClassAtom{}, i, errInvalidPattern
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
			return ruleClassAtom{}, i, errInvalidPattern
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
				return "", end, errInvalidPattern
			}
			b.WriteByte('-')
		}
		b.WriteString(right.source())
		i = end + 1
	}
	if i == len(src) {
		return "", i, errInvalidPattern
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
		return ruleBounds{}, errInvalidPattern
	}
	maximum := min(17, hi)
	if hi == infinity {
		maximum = -1
	}
	return ruleBounds{minimum: min(17, lo), maximum: maximum}, nil
}

func translatePattern(pattern string, fold, dotAll bool, repeats *ruleRepeats) (string, error) {
	src := patternUnits(pattern, fold)
	layout, err := readCaptures(src)
	if err != nil {
		return "", err
	}
	var out strings.Builder
	atom := -1
	var groupStarts []int
	for i := 0; i < len(src); i++ {
		previous := atom
		atom = out.Len()
		ch := src[i]
		switch ch {
		case '\\':
			i++
			if i == len(src) {
				return "", errInvalidPattern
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
					return "", errInvalidPattern
				}
				end := i + 2
				for end < len(src) && src[end] != '>' {
					end++
				}
				if end == len(src) {
					return "", errInvalidPattern
				}
				name := string(src[i+2 : end])
				if !asciiGroupName.MatchString(name) {
					return "", ErrRuleUnavailable
				}
				group := layout.names[name]
				if group == 0 {
					return "", errInvalidPattern
				}
				out.WriteString(layout.reference(i, group))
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
			groupStarts = append(groupStarts, atom)
			atom = -1
			if end, ok := layout.namedEnd[i]; ok {
				i = end
			} else if i+1 < len(src) && src[i+1] == '?' {
				if i+2 >= len(src) {
					return "", errInvalidPattern
				}
				switch src[i+2] {
				case ':':
					i += 2
				case '=', '!':
					out.WriteString("(?P<V8Lookahead>")
					i += 2
					continue
				default:
					// Some lookbehinds are accepted by the l engine. They
					// cannot be dropped from the rule's priority slot.
					return "", ErrRuleUnavailable
				}
			}
			// Keep even non-capturing group boundaries in Go's parse tree.
			// RE2 otherwise simplifies nested equal quantifiers before the
			// V8 replication and nullable analysis has inspected them.
			out.WriteRune('(')
		case ')':
			// readCaptures already checked group balance before translation.
			atom = groupStarts[len(groupStarts)-1]
			groupStarts = groupStarts[:len(groupStarts)-1]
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
				return "", errInvalidPattern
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
				return "", errInvalidPattern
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

func jsLineBreak(r rune) bool { return r == '\r' || r == '\n' || r == 0x2028 || r == 0x2029 }

// Execute the RE2 program with ECMAScript's four multiline terminators.
// Each instruction is visited at most once per position, including epsilon
// cycles. Rule order never depends on capture or greedy matching.
func matchesRule(p *syntax.Prog, input []rune) bool {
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
			case syntax.InstMatch:
				return true
			case syntax.InstAlt, syntax.InstAltMatch:
				pending = append(pending, inst.Out, inst.Arg)
			case syntax.InstCapture, syntax.InstNop:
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
