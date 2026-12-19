package profilehistory

import (
	"encoding/json"
	"errors"
	"maps"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/catalog/hostcreate"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/catalog/profilecreate"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/catalog/profilehistory/sqlcgen"
)

type EditRefusal struct {
	Status int
	Body   map[string]any
}

func (e *EditRefusal) Error() string { return "profile edit refused" }
func reject(n int, code string, rev *int32) error {
	b := map[string]any{"error": code}
	if rev != nil {
		b["currentRevision"] = *rev
	}
	return &EditRefusal{n, b}
}
func message(n int, code, text string) error {
	return &EditRefusal{n, map[string]any{"error": code, "message": text}}
}

type RestoreResult struct {
	CurrentRevision int32 `json:"currentRevision"`
	RestoredFrom    int32 `json:"restoredFrom"`
}
type editState struct {
	row       sqlcgen.LockProfileForEditRow
	cfg       map[string]any
	doc       map[string]any
	current   int32
	protected int32
	legacy    bool
	nonObject bool
}

func rawOf(v any) ([]byte, error) {
	b, e := json.Marshal(v)
	if e != nil {
		return nil, errors.New("invalid profile document")
	}
	return b, nil
}
func val[T any](p *T) any {
	if p == nil {
		return nil
	}
	return *p
}
func int16From(v any) *int16 {
	n, ok := v.(float64)
	if !ok {
		return nil
	}
	return new(int16(n))
}
func strFrom(v any) *string {
	s, ok := v.(string)
	if !ok {
		return nil
	}
	return &s
}
func docOf(r sqlcgen.LockProfileForEditRow, c map[string]any) map[string]any {
	var awg any
	if r.AwgProtocol != nil {
		awg = float64(*r.AwgProtocol)
	}
	return map[string]any{"name": r.Name, "description": val(r.Description), "engine": val(r.Engine), "awgProtocol": awg, "enabled": r.Enabled, "config": profilecreate.OperatorConfig(r.Protocol, c)}
}
func protectedConfig(protocol string, c map[string]any) map[string]any {
	v := maps.Clone(c)
	for k := range profilecreate.OperatorConfig(protocol, c) {
		delete(v, k)
	}
	return v
}
func checkFamily(protocol string, engine *string, c map[string]any, where string) error {
	if protocol != "xray" || engine == nil || *engine != "singbox" {
		return nil
	}
	if where == "config" && (c["subprotocol"] == "socks" || c["subprotocol"] == "http") {
		return message(400, "INVALID", "socks and http are served by the xray engine only")
	}
	if f := hostcreate.RefusedXrayField(c); f != "" {
		return &EditRefusal{400, map[string]any{"error": "SINGBOX_XRAY_FAMILY", "message": "sing-box serves the xray family only as REALITY over raw with one server name; use the xray engine for TLS, none, self-steal, several server names, other transports and socket options", "path": []string{where, f}}}
	}
	return nil
}
