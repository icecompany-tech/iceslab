package xray

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"strings"
)

// The normal routing-only comparison still sees every unowned outbound.
// Only node-generated per-grant copies can be added or removed live.
func splitProfileConfig(raw []byte, paths profilePaths) ([]byte, map[string]json.RawMessage, bool) {
	var doc tcpObject
	var out, base []json.RawMessage
	if json.Unmarshal(raw, &doc) != nil || json.Unmarshal(doc["outbounds"], &out) != nil {
		return nil, nil, false
	}
	owned := map[string]json.RawMessage{}
	for _, ob := range out {
		var o struct{ Tag string }
		if json.Unmarshal(ob, &o) != nil {
			return nil, nil, false
		}
		if !strings.HasPrefix(o.Tag, tcpPrefix) {
			base = append(base, ob)
			continue
		}
		if paths[o.Tag] == nil || owned[o.Tag] != nil {
			return nil, nil, false
		}
		owned[o.Tag] = ob
	}
	if len(owned) != len(paths) {
		return nil, nil, false
	}
	doc["outbounds"] = tcpJSON(base)
	return tcpJSON(doc), owned, true
}

func profileChanges(before, after []byte, old, next profilePaths) (json.RawMessage, []json.RawMessage, []json.RawMessage) {
	if len(old)+len(next) == 0 {
		return nil, nil, nil
	}
	was, prev, ok := splitProfileConfig(before, old)
	if !ok {
		return nil, nil, nil
	}
	now, cur, ok := splitProfileConfig(after, next)
	if !ok {
		return nil, nil, nil
	}
	routing, ok := routingOnlyChange(was, now)
	if !ok {
		return nil, nil, nil
	}
	var add, remove []json.RawMessage
	for k, v := range cur {
		if b, ok := prev[k]; ok {
			if !bytes.Equal(compact(b), compact(v)) {
				return nil, nil, nil
			}
		} else {
			add = append(add, v)
		}
	}
	for k, v := range prev {
		if cur[k] == nil {
			remove = append(remove, v)
		}
	}
	return routing, add, remove
}

// Like adu, the CLI can exit zero after only part of the operation.
// Require one empty success response per tag. Never log its payload.
func changeProfileCopies(ctx context.Context, run RunCmdFunc, bin, server, op string, obs []json.RawMessage) bool {
	if len(obs) == 0 {
		return true
	}
	file, e := os.CreateTemp("", "ice-xray-out-*.json")
	if e != nil {
		return false
	}
	defer os.Remove(file.Name())
	e = json.NewEncoder(file).Encode(map[string]any{"outbounds": obs})
	if file.Close() != nil || e != nil {
		return false
	}
	text, e := run(ctx, bin, "api", op, server, file.Name())
	if e != nil {
		return false
	}
	verb := "adding:"
	if op == "rmo" {
		verb = "removing:"
	}
	fields := strings.Fields(string(text))
	if len(fields) != len(obs)*3 {
		return false
	}
	for i, b := range obs {
		var o struct{ Tag string }
		if json.Unmarshal(b, &o) != nil || fields[i*3] != verb || fields[i*3+1] != o.Tag || fields[i*3+2] != "{}" {
			return false
		}
	}
	return true
}
