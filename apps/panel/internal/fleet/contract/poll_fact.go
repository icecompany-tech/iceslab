package contract

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"reflect"
	"slices"
	"time"
)

// RestartIncreased reports a new core restart tally against the snapshot used
// by the CAS health update. The first observation is a baseline.
func (n PollNode) RestartIncreased(h PollHealth) (string, int64, bool) {
	r := h.restart()
	if r == nil {
		return "", 0, false
	}
	old := objectOf(n.oldRestarts)
	if old == nil {
		return r.Core, r.Total, false
	}
	previous, ok := old["total"].(json.Number)
	if !ok {
		return r.Core, r.Total, false
	}
	value, err := previous.Int64()
	if err != nil || r.Total <= value {
		return r.Core, r.Total, false
	}
	return r.Core, r.Total, true
}

// Polled documents use a separate observedAt. Ignore the timestamp when comparing content.
func objectOf(raw []byte) map[string]any {
	var out map[string]any
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	if d.Decode(&out) != nil {
		return nil
	}
	return out
}
func document(v any) []byte { b, _ := json.Marshal(v); return b }
func updatedDocument(fresh, old []byte, when time.Time, heartbeat bool, checkRSS bool) ([]byte, bool) {
	n, o := objectOf(fresh), objectOf(old)
	if n == nil {
		return nil, o != nil
	}
	ts, _ := o["observedAt"].(string)
	at, err := time.Parse(time.RFC3339Nano, ts)
	delete(o, "observedAt")
	if checkRSS {
		v := func(m map[string]any) float64 { num, _ := m["rssBytes"].(json.Number); f, _ := num.Float64(); return f }
		prev, next := v(o), v(n)
		if prev == next || (prev != 0 && math.Abs(next-prev)/prev <= 0.1) {
			if r, ok := n["rssBytes"]; ok {
				o["rssBytes"] = r
			} else {
				delete(o, "rssBytes")
			}
		}
	}
	if reflect.DeepEqual(n, o) && (!heartbeat || err == nil && when.Sub(at) < 10*time.Minute) {
		return nil, false
	}
	n["observedAt"] = when.UTC().Format("2006-01-02T15:04:05.000Z")
	return document(n), true
}
func statusFailure(e error) string {
	var a *AgentError
	switch {
	case errors.As(e, &a):
		return fmt.Sprintf("HTTP %d", a.Status)
	case errors.Is(e, ErrAgentUnavailable):
		return "node or panel-client identity unavailable"
	case errors.Is(e, context.DeadlineExceeded):
		return "node health request timed out"
	default:
		return "node health request failed"
	}
}
func (n PollNode) currentIntent() []string {
	if len(n.intended) > 0 {
		return engineSet(n.intended)
	}
	want := []string{}
	if n.protocol != "none" {
		want = append(want, effectiveHostEngine(n.protocol, nil))
	}
	if n.singbox {
		want = append(want, "singbox")
	}
	return engineSet(want)
}
func (h PollHealth) restart() *PollRestarts {
	var first *PollRestarts
	for _, c := range h.Cores {
		if c.Restarts == nil {
			continue
		}
		r := *c.Restarts
		r.Total = r.Crash + r.Memory
		if r.Core == "" {
			r.Core = c.Name
		}
		if c.Name == "xray" {
			return &r
		}
		if first == nil {
			first = &r
		}
	}
	return first
}
func (h PollHealth) nextIntent(n PollNode) ([]string, string, bool, bool) {
	if h.DeclaredEngines == nil {
		return nil, "", false, false
	}
	next := engineSet(*h.DeclaredEngines)
	if slices.Equal(next, n.currentIntent()) {
		return nil, "", false, false
	}
	p := "none"
	if len(next) > 0 {
		p = next[0]
	}
	return next, p, slices.Contains(next, "singbox"), true
}

func samePollDocument(a, b []byte) bool { return reflect.DeepEqual(objectOf(a), objectOf(b)) }
