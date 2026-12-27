package contract

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
)

// CoreGateError carries the HTTP 409 body shared by the host and binding editors.
type CoreGateError struct{ Body map[string]any }

func (e *CoreGateError) Error() string { s, _ := e.Body["message"].(string); return s }

func refusal(code, message, node string, fields map[string]any) error {
	fields["error"], fields["message"], fields["nodeName"] = code, message, node
	return &CoreGateError{Body: fields}
}

type coreFacts struct {
	name, protocol string
	singbox        bool
	intended       []string
	report         *coreReport
	intent         map[string]string
}
type coreReport struct {
	Arch  string
	Cores []map[string]any
}

func readFacts(name, protocol string, singbox bool, intended []string, raw, versions []byte) (coreFacts, error) {
	f := coreFacts{name: name, protocol: protocol, singbox: singbox, intended: intended, intent: map[string]string{}}
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &f.report); err != nil {
			return f, fmt.Errorf("decode node core report: %w", err)
		}
		if f.report != nil && f.report.Cores == nil {
			return f, errors.New("node core report is missing its adapter list")
		}
	}
	var choices map[string]any
	if json.Unmarshal(versions, &choices) == nil {
		for k, v := range choices {
			if s, ok := v.(string); ok {
				f.intent[k] = s
			}
		}
	}
	return f, nil
}
func effectiveHostEngine(protocol string, pinned *string) string {
	if pinned != nil {
		return *pinned
	}
	switch protocol {
	case "shadowsocks":
		return "xray"
	case "tuic", "anytls", "shadowtls":
		return "singbox"
	default:
		return protocol
	}
}

func (f coreFacts) checkCore(protocol, engine string, awg *int, recommend func(string) (string, error)) error {
	var matching, present []map[string]any
	if f.report != nil {
		for _, row := range f.report.Cores {
			if row["engine"] == engine {
				matching = append(matching, row)
				if row["installed"] != false {
					present = append(present, row)
				}
			}
		}
	}
	if len(matching) > 0 && len(present) == 0 {
		how, err := missingCoreInstall(engine, f.intent, f.report.Arch, recommend)
		if err != nil {
			return err
		}
		remedy := "Issue a fresh installation command or file from the node page for the selected catalogue build."
		if c, ok := how["command"].(string); ok {
			remedy = c
		}
		return refusal("CORE_NOT_ON_NODE", fmt.Sprintf("Node \"%s\" has no %s core installed. Install it on the node first: %s", f.name, engine, remedy), f.name, map[string]any{"engine": engine, "howToInstall": how})
	}
	for _, c := range coreGateData.Components {
		if c.Engine != engine {
			continue
		}
		for _, row := range present {
			v, _ := row[c.Field].(string)
			v = strings.TrimSpace(v)
			if v == "" {
				continue
			}
			if verdict, reason := c.refused(v); verdict != "" {
				return refusal("CORE_VERSION_REFUSED", fmt.Sprintf("Node \"%s\" runs %s %s, which this panel refuses (%s): %s", f.name, c.Name, v, verdict, reason), f.name, map[string]any{"engine": engine, "component": c.Name, "version": v, "verdict": verdict, "reason": reason})
			}
			break
		}
	}
	if protocol != "amneziawg" || awg == nil || *awg != 3 {
		return nil
	}
	var capabilityRow, moduleRow map[string]any
	if f.report != nil {
		for _, row := range f.report.Cores {
			e, ok := row["engine"]
			if row["name"] != "amneziawg" || (ok && e != "amneziawg") {
				continue
			}
			if capabilityRow == nil {
				capabilityRow = row
			}
			if moduleRow == nil && row["installed"] != false {
				moduleRow = row
			}
		}
	}
	if moduleRow["awgProtocol"] == float64(1) {
		return refusal("AWG_PROTOCOL_MISMATCH", fmt.Sprintf("Node \"%s\" runs the AmneziaWG 1.x kernel module, which cannot serve a 3.1 profile. Rerun the AmneziaWG bootstrap on the node to move it to 3.1.", f.name), f.name, map[string]any{"profileAwgProtocol": 3, "nodeAwgProtocol": 1})
	}
	gens, _ := capabilityRow["awgGenerations"].([]any)
	for _, g := range gens {
		if g == float64(3) {
			return nil
		}
	}
	message := fmt.Sprintf("The agent on node \"%s\" is older than the AmneziaWG 3.1 interface. Rebuild the agent on the node, then bind the 3.1 profile.", f.name)
	if f.report == nil {
		message = fmt.Sprintf("Node \"%s\" has not reported yet. A 3.1 AmneziaWG profile binds once the first status poll shows the agent brings up a 3.1 interface.", f.name)
	}
	return refusal("AWG_AGENT_TOO_OLD", message, f.name, map[string]any{"neverReported": f.report == nil})
}

func (f coreFacts) checkRenderable(wanted string) error {
	if f.report == nil {
		return nil
	}
	available := []string{}
	for _, r := range f.report.Cores {
		raw, ok := r["engine"]
		if !ok {
			return nil
		}
		engine, ok := raw.(string)
		if !ok {
			return errors.New("node core report has an invalid engine")
		}
		if r["installed"] != false && !slices.Contains(available, engine) {
			available = append(available, engine)
		}
	}
	if slices.Contains(available, wanted) {
		return nil
	}
	canWait := slices.Contains(f.intended, wanted)
	if len(f.intended) == 0 {
		canWait = (f.protocol != "none" && effectiveHostEngine(f.protocol, nil) == wanted) || (f.singbox && wanted == "singbox")
	}
	reported := strings.Join(available, ", ")
	if reported == "" {
		reported = "no core at all"
	}
	message := fmt.Sprintf("Node \"%s\" cannot serve this profile: it needs the %s core and this node reports %s.", f.name, wanted, reported)
	if canWait {
		message += fmt.Sprintf(" The node's agent declares %s but reports no such core. If its bootstrap has just run, the next status poll will show it; otherwise run the %s bootstrap on the node again.", wanted, wanted)
	}
	return refusal("PROFILE_DOES_NOT_RUN_ON_NODE", message, f.name, map[string]any{"neededEngine": wanted, "reportedEngines": available, "canWait": canWait})
}

// The list of generations supported by the agent alone does not identify
// the running kernel module. Ambiguous reports cannot authorize a device.
func (f coreFacts) confirmedAWG3() bool {
	if f.report == nil {
		return false
	}
	found := false
	for _, row := range f.report.Cores {
		if row["name"] != "amneziawg" {
			continue
		}
		engine, pinned := row["engine"]
		if found || (pinned && engine != "amneziawg") || row["installed"] != true || row["awgProtocol"] != float64(3) {
			return false
		}
		found = true
	}
	return found
}
