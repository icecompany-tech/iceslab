// Package hostcreate creates operator hosts and, when necessary, their bindings.
package hostcreate

import (
	"encoding/json"
	"fmt"
	"github.com/google/uuid"
	"strings"
)

// CoreProfile holds the Fleet decision inputs from the locked Catalog row.
type CoreProfile struct {
	Protocol    string
	Engine      *string
	AWGProtocol *int
}
type Hiding struct {
	CascadeID   uuid.UUID `json:"cascadeId"`
	CascadeName string    `json:"cascadeName"`
}
type Host struct {
	ID                  uuid.UUID `json:"id"`
	BindingID           uuid.UUID `json:"bindingId"`
	Remark              string    `json:"remark"`
	Priority            int       `json:"priority"`
	Enabled             bool      `json:"enabled"`
	AddressOverride     *string   `json:"addressOverride"`
	PortOverride        *int      `json:"portOverride"`
	SNIOverride         *string   `json:"sniOverride"`
	HostHeaderOverride  *string   `json:"hostHeaderOverride"`
	PathOverride        *string   `json:"pathOverride"`
	FingerprintOverride *string   `json:"fingerprintOverride"`
	ALPN                []string  `json:"alpn"`
	AllowInsecure       bool      `json:"allowInsecure"`
	SecurityLayer       string    `json:"securityLayer"`
	DisableForFormats   []string  `json:"disableForFormats"`
	ServerDescription   *string   `json:"serverDescription"`
	IsHidden            bool      `json:"isHidden"`
	CreatedAt           string    `json:"createdAt"`
	UpdatedAt           string    `json:"updatedAt"`
	HiddenByCascade     *Hiding   `json:"hiddenByCascade"`
}

// Refusal carries the public response fields of a known business refusal.
type Refusal struct {
	Status int
	Body   map[string]any
}

func (e *Refusal) Error() string {
	if msg, ok := e.Body["message"].(string); ok {
		return msg
	}
	return "host creation refused"
}
func missing(kind, raw string) error {
	return &Refusal{404, map[string]any{"error": "NOT_FOUND", "message": kind + " " + raw + " not found"}}
}
func socketConflict(port int32, tr, node, owner string) error {
	upper := strings.ToUpper(tr)
	msg := fmt.Sprintf("Port %d/%s on node \"%s\" is already used by profile \"%s\". A second %s protocol on the same port needs a demultiplexer, which the panel does not do yet. Pick a different port.", port, upper, node, owner, upper)
	return &Refusal{409, map[string]any{"error": "PORT_TAKEN_PROFILE", "message": msg, "conflicts": []map[string]any{{"kind": "profile", "name": owner, "port": port, "transport": tr}}}}
}

type config struct {
	Security    *string  `json:"security"`
	Network     string   `json:"network"`
	RealityMode string   `json:"realityMode"`
	Names       []string `json:"realityServerNames"`
}

func readConfig(raw []byte) (config, error) {
	var v config
	err := json.Unmarshal(raw, &v)
	if err != nil {
		return config{}, fmt.Errorf("invalid stored profile config: %w", err)
	}
	return v, nil
}
func transport(protocol, network string) string {
	if protocol == "xray" && network == "kcp" || protocol == "hysteria" || protocol == "amneziawg" || protocol == "tuic" {
		return "udp"
	}
	return "tcp"
}
func checkSNI(protocol string, engine *string, c config, sni *string, layer string) error {
	if protocol != "xray" || sni == nil || *sni == "" || layer == "tls" || layer == "none" || (c.Security != nil && *c.Security != "reality") || c.RealityMode == "self-steal" || len(c.Names) == 0 {
		return nil
	}
	names := c.Names
	if engine != nil && *engine == "singbox" {
		names = names[:1]
	}
	for _, n := range names {
		if n == *sni {
			return nil
		}
	}
	return &Refusal{400, map[string]any{"error": "SNI_MISMATCH", "message": "SNI \"" + *sni + "\" is not served by this profile. REALITY answers only for: " + strings.Join(names, ", "), "expected": names}}
}
