package mirror

import "errors"

// RuleTemplateType gives the stored frame type for a public format.
func RuleTemplateType(format string) string {
	if format == "clash" {
		return "mihomo"
	}
	return templateTypes[format]
}

// RuleProblem validates operator edits with the matcher used for serving files.
// A stored expression outside the supported language needs an authoritative matcher.
func RuleProblem(pattern string) (string, error) {
	_, _, err := compileRequestRule(pattern)
	switch {
	case err == nil:
		return "", nil
	case errors.Is(err, errNotLinear):
		return "Pattern uses a backreference or a lookahead, which User-Agent rules do not support; rewrite it without", nil
	case errors.Is(err, errInvalidPattern):
		return "Invalid regex pattern", nil
	default:
		return "", ErrRuleUnavailable
	}
}

// TestRule evaluates one enabled rule at its position in the operator's list.
func TestRule(pattern, ua string) (bool, error) {
	program, fold, err := compileRequestRule(pattern)
	if errors.Is(err, errInvalidPattern) {
		return false, nil
	}
	if err != nil {
		return false, ErrRuleUnavailable
	}
	return matchesRule(program, ruleInput(ua, fold)), nil
}
