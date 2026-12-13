package routingpresets

import (
	"fmt"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/routing/edits"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/routing/entries"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

type edit struct {
	name  *string
	rules []storedRule
}
type storedRule struct {
	Match  []string `json:"match"`
	Action string   `json:"action"`
	Note   string   `json:"note"`
}

func parseEdit(c *edits.Input, create bool) (edit, error) {
	var in edit
	if _, ok := c.Object["name"]; ok || create {
		in.name = c.Text(edits.Value(c.Object, "name"), []any{"name"}, true, 1, 64, "Name is required", "Name too long")
	}
	_, set := c.Object["rules"]
	if set || create {
		list := c.Array(edits.Value(c.Object, "rules"), []any{"rules"})
		if list != nil {
			in.rules = make([]storedRule, 0, len(list))
			for i, item := range list {
				obj, ok := item.(map[string]any)
				if !ok {
					c.Type("object", []any{"rules", i}, item)
					continue
				}
				r := storedRule{Match: c.Strings(edits.Value(obj, "match"), []any{"rules", i, "match"}, true, 1, 256, 253, "a rule needs at least one matcher")}
				r.Action, _ = obj["action"].(string)
				if !slices.Contains([]string{"direct", "block", "proxy"}, r.Action) {
					c.Issue(map[string]any{"code": "invalid_value", "values": []string{"direct", "block", "proxy"}, "path": []any{"rules", i, "action"}, "message": "a device rule goes direct, block or proxy; warp is a node egress and has no meaning on a device"})
				}
				if note, ok := obj["note"]; ok {
					if s := c.Text(note, []any{"rules", i, "note"}, false, 0, 200, "", ""); s != nil {
						r.Note = *s
					}
				}
				in.rules = append(in.rules, r)
			}
			c.ArraySize(len(list), []any{"rules"}, 0, 256, "")
		}
	}
	if r := c.Refusal(); r != nil {
		return in, fmt.Errorf("invalid routing preset: %w", r)
	}
	return in, nil
}
func builtin(s string) bool { return s == "proxy-all" || s == "ru-split" || s == "cn-split" }
func checkBuiltin(s string) error {
	if builtin(s) {
		return &kernel.Refusal{Code: "ROUTING_PRESET_BUILT_IN", Message: fmt.Sprintf("\"%s\" is a built-in preset: it cannot be changed or deleted. Make an own preset from its rules instead.", s)}
	}
	return nil
}

var devicePort = regexp.MustCompile(`^port:([0-9]{1,5})(?:-([0-9]{1,5}))?$`)
var deviceList = regexp.MustCompile(`^ext(-ip)?:(rs-[a-f0-9]{26}):list$`)

func permitted(m string) bool {
	if g := devicePort.FindStringSubmatch(m); g != nil {
		lo, _ := strconv.Atoi(g[1])
		hi := lo
		if g[2] != "" {
			hi, _ = strconv.Atoi(g[2])
		}
		return lo > 0 && lo <= hi && hi <= 65535
	}
	if strings.HasPrefix(m, "ext:") || strings.HasPrefix(m, "ext-domain:") || strings.HasPrefix(m, "ext-ip:") {
		return false
	}
	return entries.OperatorPolicyEntry(m) != ""
}
