package templates

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/render"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/templates/sqlcgen"
	"go.yaml.in/yaml/v3"
)

func sampleNodes() []render.ConfigEndpoint {
	const id = "11111111-1111-4111-8111-111111111111"
	// Public material of the fixed, unconnected Fastify configuration fixtures.
	a := render.RealityLink{UUID: id, Name: "dry-run-1", Host: "node-1.example.com", Port: 443, PublicKey: "aWNlc2xhYi1kcnlydW4tcmVhbGl0eS1maXh0dXJlLTA", ShortID: "0123abcd", SNI: "www.example.com", Flow: new("xtls-rprx-vision"), Fingerprint: new("chrome"), Network: new("raw"), SecurityLayer: "default"}
	b := render.RealityLink{UUID: id, Name: "dry-run-2", Host: "node-2.example.com", Port: 443, SNI: "node-2.example.com", Flow: new(""), Fingerprint: new("chrome"), Network: new("ws"), Path: "/ws", SecurityLayer: "tls"}
	c := render.RealityLink{Name: "dry-run-3", Host: "node-3.example.com", Port: 443}
	return []render.ConfigEndpoint{{NodeID: "dry-1", Protocol: "xray", Subprotocol: "vless", Link: a}, {NodeID: "dry-2", Protocol: "xray", Subprotocol: "trojan", Link: b, PathSet: true}, {NodeID: "dry-3", Protocol: "hysteria", Password: "dry-run", Link: c}}
}
func sampleText(t, body string) (string, error) {
	if e := validateBody(t, body); e != nil {
		return "", e
	}
	// The operator sample uses the default mihomo dialect for all three YAML frames.
	format := "mihomo"
	build := render.BuildMihomo
	switch t {
	case "singbox":
		format = "singbox"
		build = render.BuildSingbox
	case "xray-json":
		format = "xrayjson"
		build = render.BuildXrayJSON
	case "xray-json-array":
		format = "xrayjson-array"
		build = render.BuildXrayJSONArray
	}
	f, e := render.ParseConfigFrame(format, body)
	if e != nil {
		return "", invalid("the template does not match the selected configuration format", 0, 0)
	}
	out, e := build(sampleNodes(), render.ConfigOptions{Frame: f})
	if e != nil {
		return "", invalid("the template cannot be rendered with the sample nodes", 0, 0)
	}
	return out, nil
}

type samplePreview struct {
	CurrentRevision int64  `json:"currentRevision"`
	Rendered        string `json:"rendered"`
}

func (s *Store) preview(ctx context.Context, id uuid.UUID) (samplePreview, error) {
	st, e := read(ctx, s, func(q *sqlcgen.Queries) (state, error) { return active(ctx, q, id) })
	if e != nil {
		var m *missingRevision
		if errors.As(e, &m) {
			return samplePreview{}, &writeError{code: "NOT_FOUND", message: "Template " + id.String() + " not found"}
		}
		return samplePreview{}, e
	}
	body, e := sampleText(st.template.Type, st.doc.Body)
	return samplePreview{st.current, body}, e
}

type sampleWarning struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}
type sampleCheck struct {
	OK      *bool  `json:"ok"`
	Message string `json:"message,omitempty"`
}
type sampleResult struct {
	OK       *bool           `json:"ok"`
	Rendered string          `json:"rendered"`
	Check    sampleCheck     `json:"check"`
	Warnings []sampleWarning `json:"warnings"`
}

func hasSample(v any) bool {
	s, ok := v.(string)
	if !ok {
		return false
	}
	for _, n := range []string{"dry-run-1", "dry-run-2", "dry-run-3"} {
		if strings.HasPrefix(s, n) {
			return true
		}
	}
	return false
}
func members(a any, key string) bool {
	rows, _ := a.([]any)
	for _, r := range rows {
		m, _ := r.(map[string]any)
		if key == "name" {
			if hasSample(m[key]) {
				return true
			}
			continue
		}
		if key == "outbounds" && m["type"] != "selector" && m["type"] != "urltest" {
			continue
		}
		list, _ := m[key].([]any)
		for _, v := range list {
			if hasSample(v) {
				return true
			}
		}
	}
	return false
}
func checkSample(ctx context.Context, t, body string) (sampleResult, error) {
	txt, e := sampleText(t, body)
	if e != nil {
		return sampleResult{}, e
	}
	o := sampleResult{Rendered: txt, Warnings: []sampleWarning{}}
	warn := func(c, m string) { o.Warnings = append(o.Warnings, sampleWarning{c, m}) }
	var interrupted bool
	if !isJSONType(t) {
		var rows map[string]any
		if e = yaml.Unmarshal([]byte(txt), &rows); e != nil {
			return sampleResult{}, errors.New("invalid rendered YAML")
		}
		if !members(rows["proxies"], "name") {
			warn("NO_NODE_IN_PROXIES", "no node reached `proxies`: every client would get an empty list")
		}
		if !members(rows["proxy-groups"], "proxies") {
			warn("NO_GROUP_HOLDS_NODE", "no proxy group holds a node: rules have nothing to send traffic through")
		}
		o.Check = sampleCheck{Message: "not checked: the panel carries no mihomo core"}
	} else {
		configs := []json.RawMessage{json.RawMessage(txt)}
		switch t {
		case "singbox":
			var cfg map[string]any
			if e = json.Unmarshal([]byte(txt), &cfg); e != nil {
				return sampleResult{}, errors.New("invalid rendered JSON")
			}
			if !members(cfg["outbounds"], "outbounds") {
				warn("NO_SELECTOR_HOLDS_NODE", "no selector or urltest group holds a node: the client cannot pick a server")
			}
		case "xray-json-array":
			if e = json.Unmarshal([]byte(txt), &configs); e != nil {
				return sampleResult{}, errors.New("invalid rendered JSON array")
			}
		}
		o.Check, interrupted, e = checkCore(ctx, t, configs)
		if e != nil {
			return sampleResult{}, e
		}
	}
	o.OK = o.Check.OK
	if len(o.Warnings) > 0 || interrupted {
		o.OK = new(false)
	}
	return o, nil
}
func hashBody(v string) string { x := sha256.Sum256([]byte(v)); return hex.EncodeToString(x[:]) }
func (s *Store) badge(ctx context.Context, t, body string, result *bool, at time.Time) error {
	builtin := ""
	for _, d := range defaults() {
		if d.Type == t {
			builtin = hashBody(d.Body)
			break
		}
	}
	if builtin == "" {
		return errors.New("unknown template type")
	}
	_, e := write(ctx, s, func(q *sqlcgen.Queries) (int, error) {
		if err := q.LockTemplateChecks(ctx, t); err != nil {
			return 0, fmt.Errorf("lock template checks: %w", err)
		}
		if err := q.PutTemplateCheck(ctx, sqlcgen.PutTemplateCheckParams{Kind: t, Digest: hashBody(body), Result: result, Stamp: at.UTC().Truncate(time.Millisecond)}); err != nil {
			return 0, fmt.Errorf("save template check: %w", err)
		}
		if err := q.PruneTemplateChecks(ctx, sqlcgen.PruneTemplateChecksParams{Kind: t, BuiltinDigest: builtin}); err != nil {
			return 0, fmt.Errorf("prune template checks: %w", err)
		}
		return 0, nil
	})
	return e
}
