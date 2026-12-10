package contract

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

//go:generate node --experimental-strip-types generate_core_gate.mjs
//go:embed core_gate_manifest.json
var coreGateManifest []byte

type gateRelease struct {
	Version, Tag, Commit string
	Hashes               map[string]string
}
type gateComponent struct {
	Name, Engine, Field, Pinned string
	Pair                        []string
	Releases                    []gateRelease
	KnownBad                    []struct{ From, Before, Reason string }
	Ceiling                     *struct{ Max, Reason string }
}

//nolint:gochecknoglobals // The embedded release catalogue is decoded once and only read thereafter.
var coreGateData = func() struct {
	Scripts    map[string]string
	Components []gateComponent
} {
	var d struct {
		Scripts    map[string]string
		Components []gateComponent
	}
	if err := json.Unmarshal(coreGateManifest, &d); err != nil {
		panic(err)
	}
	return d
}()
var coreVersionShape = regexp.MustCompile(`^v?([0-9]+(?:\.[0-9]+)*)(?:-([0-9A-Za-z.]+))?$`)

func versionOrder(a, b string) (int, bool) {
	ma, mb := coreVersionShape.FindStringSubmatch(strings.TrimSpace(a)), coreVersionShape.FindStringSubmatch(strings.TrimSpace(b))
	if ma == nil || mb == nil {
		return 0, false
	}
	va, vb := strings.Split(ma[1], "."), strings.Split(mb[1], ".")
	for i := range max(len(va), len(vb)) {
		var x, y float64
		if i < len(va) {
			x, _ = strconv.ParseFloat(va[i], 64)
		}
		if i < len(vb) {
			y, _ = strconv.ParseFloat(vb[i], 64)
		}
		if x < y {
			return -1, true
		}
		if x > y {
			return 1, true
		}
	}
	return 0, ma[2] == mb[2]
}
func (c gateComponent) refused(v string) (string, string) {
	if !coreVersionShape.MatchString(v) {
		return "", ""
	}
	for _, bad := range c.KnownBad {
		lower, ok := versionOrder(v, bad.From)
		if bad.From != "" && (!ok || lower < 0) {
			continue
		}
		upper, ok := versionOrder(v, bad.Before)
		if bad.Before != "" && (!ok || upper >= 0) {
			continue
		}
		return "known-bad", bad.Reason
	}
	if c.Ceiling != nil {
		if x, ok := versionOrder(v, c.Ceiling.Max); ok && x > 0 {
			return "above-ceiling", c.Ceiling.Reason
		}
	}
	return "", ""
}
func (c gateComponent) release(v string) *gateRelease {
	v = strings.TrimPrefix(strings.TrimSpace(v), "v")
	for i := range c.Releases {
		if c.Releases[i].Version == v {
			return &c.Releases[i]
		}
	}
	return nil
}
func missingCoreInstall(engine string, intent map[string]string, arch string, recommend func(string) (string, error)) (map[string]any, error) {
	var vars []string
	why := ""
	for _, c := range coreGateData.Components {
		if c.Engine != engine {
			continue
		}
		choice, ok := intent[c.Name]
		switch engine {
		case "xray", "singbox", "mtproto", "mieru", "hysteria":
			if choice == "" {
				rec, err := recommend(engine)
				if err != nil {
					return nil, err
				}
				if rec != "" {
					choice, ok = rec, true
				}
			}
			if choice != "" && c.release(choice) == nil {
				return map[string]any{"command": nil, "pinned": false, "why": "catalog"}, nil
			}
		}
		if !ok {
			choice = c.Pinned
		}
		rel := c.release(choice)
		reason := ""
		switch {
		case rel == nil || len(c.Pair) != 2:
			reason = "unpinned"
		case rel.Commit != "":
			vars = append(vars, c.Pair[0]+"="+rel.Tag, c.Pair[1]+"="+rel.Commit)
		case arch == "":
			reason = "no-arch"
		case rel.Hashes[arch] == "":
			reason = "no-asset"
		default:
			vars = append(vars, c.Pair[0]+"="+rel.Version, c.Pair[1]+"="+rel.Hashes[arch])
		}
		if why == "" {
			why = reason
		}
	}
	prefix := "sudo "
	if len(vars) > 0 {
		prefix += "env " + strings.Join(vars, " ") + " "
	}
	script, ok := coreGateData.Scripts[engine]
	if !ok {
		return nil, fmt.Errorf("unknown core engine %q", engine)
	}
	out := map[string]any{"command": prefix + "bash /opt/iceslab-node/apps/node/scripts/" + script + " --restart-agent", "pinned": why == ""}
	if why != "" {
		out["why"] = why
	}
	return out, nil
}
