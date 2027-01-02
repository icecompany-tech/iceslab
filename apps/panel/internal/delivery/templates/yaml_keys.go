package templates

import (
	"math"
	"math/big"
	"regexp"
	"strconv"
	"strings"

	"go.yaml.in/yaml/v3"
)

// yaml-js compares scalar keys by their resolved JavaScript value. In its
// YAML 1.2 core schema, 01 is decimal, 0o10 is octal, and 0b10 is a string.
var yamlNumber = regexp.MustCompile(`^[-+]?(?:\.[0-9]+|[0-9]+(?:\.[0-9]*)?)(?:[eE][-+]?[0-9]+)?$`)
var yamlRadix = regexp.MustCompile(`^(?:0o[0-7]+|0x[0-9a-fA-F]+)$`)

type scalarKey struct{ kind, value string }

func resolvedKey(n *yaml.Node) (scalarKey, bool) {
	v := n.Value
	key := scalarKey{"string", v}
	if n.Style&yaml.TaggedStyle != 0 {
		if n.ShortTag() == "!!str" {
			return key, true
		}
		// A tagged key can use a tag-independent spelling such as !!int "1".
	} else if n.Style&(yaml.SingleQuotedStyle|yaml.DoubleQuotedStyle|yaml.LiteralStyle|yaml.FoldedStyle) != 0 {
		return key, true
	}
	var number float64
	switch {
	case v == "~" || v == "" || v == "null" || v == "Null" || v == "NULL":
		return scalarKey{kind: "null"}, true
	case v == "true" || v == "True" || v == "TRUE" || v == "false" || v == "False" || v == "FALSE":
		return scalarKey{"bool", strings.ToLower(v)}, true
	case v == ".nan" || v == ".NaN" || v == ".NAN":
		return scalarKey{}, false // NaN !== NaN
	case v == ".inf" || v == ".Inf" || v == ".INF" || v == "+.inf" || v == "+.Inf" || v == "+.INF":
		number = math.Inf(1)
	case v == "-.inf" || v == "-.Inf" || v == "-.INF":
		number = math.Inf(-1)
	case yamlRadix.MatchString(v):
		// ParseFloat's hex form requires an exponent. Octal digits convert exactly
		// to groups of three binary digits; use big.Int for JS-sized rounding.
		number = radixNumber(v)
	case yamlNumber.MatchString(v):
		number, _ = strconv.ParseFloat(v, 64)
	default:
		return key, true
	}
	if number == 0 {
		number = 0
	} // JavaScript -0 and +0 compare equal.
	return scalarKey{"number", strconv.FormatFloat(number, 'g', -1, 64)}, true
}

func radixNumber(v string) float64 {
	base, maxDigits := 16, 256
	if v[1] == 'o' {
		base, maxDigits = 8, 342
	}
	digits := strings.TrimLeft(v[2:], "0")
	if len(digits) > maxDigits {
		return math.Inf(1)
	}
	if digits == "" {
		return 0
	}
	n, _ := new(big.Int).SetString(digits, base)
	val, _ := new(big.Float).SetInt(n).Float64()
	return val
}
