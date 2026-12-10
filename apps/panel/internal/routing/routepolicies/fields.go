package routepolicies

import (
	"encoding/json"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/httpjson"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/routing/edits"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/routing/entries"
)

func parseEdit(c *edits.Input, create bool) (edit, *httpjson.Answer) {
	var in edit
	if _, ok := c.Object["name"]; ok || create {
		in.name = c.Text(edits.Value(c.Object, "name"), []any{"name"}, false, 1, 64, "", "")
	}
	if v, ok := c.Object["directDomains"]; ok {
		in.directDomains = c.Strings(v, []any{"directDomains"}, false, 0, 512, 253, "")
	}
	if v, ok := c.Object["blockDomains"]; ok {
		in.blockDomains = c.Strings(v, []any{"blockDomains"}, false, 0, 512, 253, "")
	}
	if v, ok := c.Object["ordinal"]; ok && create {
		n, ok := v.(json.Number)
		if !ok {
			c.Type("number", []any{"ordinal"}, v)
		} else if x, valid := c.Number("ordinal", string(n), httpjson.NumberRules{Int: true, Min: new(1.0), Max: new(254.0)}); valid {
			in.ordinal = new(int32(x))
		}
	}
	if create && !c.Aborted && len(in.directDomains)+len(in.blockDomains) == 0 {
		c.Custom([]any{"blockDomains"}, "a policy with no domains does nothing: add at least one direct or block rule")
	}
	if bad := c.Failure(); bad != nil {
		return in, bad
	}
	seen := map[string]bool{}
	var bad []string
	for _, ls := range [][]string{in.directDomains, in.blockDomains} {
		for _, e := range ls {
			if !seen[e] && entries.OperatorPolicyEntry(e) == "" {
				bad = append(bad, e)
				seen[e] = true
			}
		}
	}
	if len(bad) > 0 {
		return in, httpjson.Refused(400, &kernel.Refusal{Code: "ROUTE_POLICY_ENTRY_UNKNOWN", Message: "not a name or an address a rule can match: " + edits.Quoted(bad) + ". Names: geosite:TAG, ext:SET:TAG, domain:NAME, full:NAME, keyword:WORD, regexp:PATTERN, a hostname. Addresses: geoip:TAG, ext-ip:SET:TAG, an IP or a CIDR.", Fields: map[string]any{"entries": bad}})
	}
	return in, nil
}
