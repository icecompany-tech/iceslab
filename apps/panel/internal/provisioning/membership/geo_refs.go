package membership

import (
	"encoding/json"
	"errors"
	"strings"

	fleet "github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/contract"
	routing "github.com/icecompany-tech/iceslab/apps/panel/internal/routing/contract"
)

var errGeoRef = errors.New("invalid rendered geo reference")

// renderedGeoRefs collects Xray data sets and the individual rule sets
// opened by Chain. Both the basename and the absolute path may be present.
func renderedGeoRefs(data []byte) (map[string][]string, error) {
	var value any
	if json.Unmarshal(data, &value) != nil {
		return nil, errGeoRef
	}
	refs := map[string][]string{}
	seen := map[string]bool{}
	var visit func(any, string) error
	visit = func(v any, path string) error {
		switch x := v.(type) {
		case []any:
			for _, child := range x {
				if err := visit(child, path); err != nil {
					return err
				}
			}
		case map[string]any:
			for key, child := range x {
				if strings.Contains(key, ".") {
					continue
				}
				if err := visit(child, path+"."+key); err != nil {
					return err
				}
			}
		case string:
			// Only routing matchers and rule-set file locations carry Geo
			// references. Credentials and endpoint names are opaque.
			switch path {
			case ".policy.rules.match.domain", ".policy.rules.match.ip",
				".dns.servers.domains", ".dns.servers.expectIps",
				".cascade.fragments.routingRules.domain", ".cascade.fragments.routingRules.ip",
				".chain.userCore.fragments.routingRules.domain", ".chain.userCore.fragments.routingRules.ip":
			case ".chain.config.route.rule_set.path":
				if !strings.HasPrefix(x, "/etc/iceslab-node/geo/") && !strings.HasPrefix(x, "iceslab-") {
					return errGeoRef
				}
			default:
				return nil
			}
			file := strings.TrimPrefix(x, "/etc/iceslab-node/geo/")
			if path == ".chain.config.route.rule_set.path" {
				if !strings.HasPrefix(file, "iceslab-") || !strings.HasSuffix(file, ".json") || !fleet.ValidAssetName(file) {
					return errGeoRef
				}
				if !seen[file] {
					set, tag, _ := strings.Cut(strings.TrimSuffix(strings.TrimPrefix(file, "iceslab-"), ".json"), ".")
					refs[set] = append(refs[set], tag)
					seen[file] = true
				}
				return nil
			}
			if !strings.HasPrefix(x, "geoip:") && !strings.HasPrefix(x, "geosite:") && !strings.HasPrefix(x, "ext:") && !strings.HasPrefix(x, "ext-domain:") && !strings.HasPrefix(x, "ext-ip:") {
				return nil
			}
			ref := routing.ParseGeoRef(x, "")
			if ref == nil {
				return errGeoRef
			}
			set := ref.Set
			if strings.HasSuffix(set, ".dat") {
				if !fleet.ValidAssetName(set) {
					return errGeoRef
				}
				set = strings.TrimPrefix(strings.TrimSuffix(set, ".dat"), "iceslab-")
			}
			if !fleet.ValidAssetName("iceslab-" + set + ".dat") {
				return errGeoRef
			}
			if _, ok := refs[set]; !ok {
				refs[set] = nil
			}
		}
		return nil
	}
	if err := visit(value, ""); err != nil {
		return nil, err
	}
	return refs, nil
}
