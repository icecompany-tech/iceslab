package hostcreate

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"

	"github.com/google/uuid"
	catalog "github.com/icecompany-tech/iceslab/apps/panel/internal/catalog/contract"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/catalog/hostcreate/sqlcgen"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/catalog/profileinput"
)

// CheckXHTTP checks the exact effective socket options before writing a
// binding or enqueueing a new desired revision.
func CheckXHTTP(protocol string, cfg, overrides map[string]any) error {
	if issue := profileinput.XHTTPIssue(protocol, cfg, overrides); issue != nil {
		return &Refusal{400, map[string]any{
			"error": "VALIDATION_ERROR", "message": issue["message"],
			"path": issue["path"], "issues": []profileinput.Issue{issue},
		}}
	}
	return nil
}

func fieldRefused(c map[string]any) string {
	if c["subprotocol"] == "socks" || c["subprotocol"] == "http" {
		return ""
	}
	set := func(v any) bool { return v != nil && v != "" }
	if set(c["security"]) && c["security"] != "reality" {
		return "security"
	}
	if c["realityMode"] == "self-steal" {
		return "realityMode"
	}
	if set(c["network"]) && c["network"] != "raw" {
		return "network"
	}
	if n, ok := c["realityServerNames"].([]any); ok && len(n) > 1 {
		return "realityServerNames"
	}
	for _, k := range []string{"tcpUserTimeout", "tcpKeepAliveIdle", "tcpKeepAliveInterval"} {
		if set(c[k]) {
			return k
		}
	}
	return ""
}

func slot(p string, e *string, awg *int16) string {
	if p == "amneziawg" {
		if awg != nil && *awg == 3 {
			return p + "|3"
		}
		return p + "|1"
	}
	return p + "|" + catalog.EffectiveEngine(p, e)
}
func subnet(c map[string]any) string {
	if s, ok := c["subnet"].(string); ok {
		return s
	}
	return catalog.DefaultAWGSubnet
}

// The legacy schema admits decimal octets wider than 255 and leading zeroes.
// Match the range calculation used by node-core-gate.ts for these stored profiles.
func interval(s string) (float64, float64, bool) {
	ip, bits, ok := strings.Cut(strings.TrimSpace(s), "/")
	if !ok {
		return 0, 0, false
	}
	number := func(s string) (int64, bool) {
		if s == "" {
			return 0, false
		}
		for _, r := range s {
			if r < '0' || r > '9' {
				return 0, false
			}
		}
		v, e := strconv.ParseInt(s, 10, 64)
		return v, e == nil
	}
	n, ok := number(bits)
	if !ok || n > 32 {
		return 0, 0, false
	}
	parts := strings.Split(ip, ".")
	if len(parts) != 4 {
		return 0, 0, false
	}
	var oct [4]int64
	for i, s := range parts {
		v, ok := number(s)
		if !ok {
			return 0, 0, false
		}
		oct[i] = v
	}
	ipn := float64(uint32(oct[0])<<24) + float64(int32(oct[1])<<16) + float64(int32(oct[2])<<8) + float64(oct[3])
	size := math.Exp2(float64(32 - n))
	lo := math.Floor(ipn/size) * size
	return lo, lo + size - 1, true
}
func overlap(a, b string) bool {
	lo, hi, ok := interval(a)
	l, h, o := interval(b)
	return ok && o && lo <= h && l <= hi
}
func mtu(v any) float64 {
	if n, ok := v.(float64); ok {
		return n
	}
	return 1400
}

func catalogGates(node string, id uuid.UUID, p sqlcgen.HostProfileRow, rows []sqlcgen.OccupiedAdaptersRow) error {
	var cfg map[string]any
	if json.Unmarshal(p.Config, &cfg) != nil {
		return errors.New("invalid stored profile configuration")
	}
	if err := CheckSingboxXrayFamily(p.Protocol, p.Engine, p.Config); err != nil {
		return err
	}
	if err := CheckXHTTP(p.Protocol, cfg, nil); err != nil {
		return err
	}
	mine := slot(p.Protocol, p.Engine, p.AwgProtocol)
	if p.Protocol == "amneziawg" {
		for _, r := range rows {
			if r.ProfileID == id || slot(r.Protocol, r.Engine, r.AwgProtocol) == mine {
				continue
			}
			var c map[string]any
			if json.Unmarshal(r.Config, &c) != nil {
				return errors.New("invalid stored subnet config")
			}
			a, b := subnet(cfg), subnet(c)
			if overlap(a, b) {
				msg := fmt.Sprintf("Node \"%s\" already serves AmneziaWG profile \"%s\" of the other generation on %s, which overlaps %s. The two run as separate interfaces and need separate subnets: give this profile a subnet of its own.", node, r.Name, b, a)
				return &Refusal{409, map[string]any{"error": "AWG_SUBNET_OVERLAP", "message": msg, "nodeName": node, "subnet": a, "otherProfileName": r.Name, "otherSubnet": b}}
			}
		}
	}
	for _, r := range rows {
		if slot(r.Protocol, r.Engine, r.AwgProtocol) != mine {
			continue
		}
		switch mine {
		case "xray|xray", "xray|singbox", "tuic|singbox", "anytls|singbox", "hysteria|singbox", "shadowsocks|singbox", "shadowtls|singbox":
			return nil
		case "mieru|mieru":
			var c, o map[string]any
			if json.Unmarshal(r.Config, &c) != nil || json.Unmarshal(r.Overrides, &o) != nil {
				return errors.New("invalid stored MTU config")
			}
			m := mtu(c["mtu"])
			if o["hasMtu"] == true {
				m = mtu(o["mtu"])
			}
			want := mtu(cfg["mtu"])
			if m == want {
				continue
			}
			msg := fmt.Sprintf("mieru on node \"%s\" already runs with MTU %g (\"%s\"); a second mieru inbound there must use the same MTU, not %g. One mita process holds one MTU, and the agent would refuse the push.", node, m, r.HeldBy, want)
			return &Refusal{409, map[string]any{"error": "MIERU_MTU_MISMATCH", "message": msg, "nodeName": node, "mtu": m, "wanted": want, "heldBy": r.HeldBy}}
		default:
			_, eng, _ := strings.Cut(mine, "|")
			switch mine {
			case "amneziawg|3":
				eng = "AmneziaWG 3.1"
			case "amneziawg|1":
				eng = "AmneziaWG 1.x"
			}
			msg := fmt.Sprintf("node \"%s\" already has an inbound %s on the %s engine: \"%s\". The node holds one such inbound today; a second one would silently replace the first.", node, p.Protocol, eng, r.HeldBy)
			return &Refusal{409, map[string]any{"error": "ADAPTER_SLOT_TAKEN", "message": msg, "nodeName": node, "protocol": p.Protocol, "engine": eng, "heldBy": r.HeldBy}}
		}
	}
	return nil
}

// CheckSingboxXrayFamily is the update-time part of the adapter gate. Unlike
// CatalogGates it does not inspect occupied slots or node-reported cores.
func CheckSingboxXrayFamily(protocol string, engine *string, raw []byte) error {
	return CheckSingboxXrayFamilyWithOverrides(protocol, engine, raw, nil)
}

// CheckSingboxXrayFamilyWithOverrides is the update-time check when the
// offending field may have come from the binding override document.
func CheckSingboxXrayFamilyWithOverrides(protocol string, engine *string, raw []byte, overrides map[string]any) error {
	if protocol != "xray" || engine == nil || *engine != "singbox" {
		return nil
	}
	var cfg map[string]any
	if json.Unmarshal(raw, &cfg) != nil || cfg == nil {
		return errors.New("invalid stored profile configuration")
	}
	if f := fieldRefused(cfg); f != "" {
		source := "config"
		if overrides != nil {
			if _, ok := overrides[f]; ok {
				source = "overrides"
			}
		}
		return &Refusal{400, map[string]any{"error": "SINGBOX_XRAY_FAMILY", "message": "sing-box serves the xray family only as REALITY over raw with one server name; use the xray engine for TLS, none, self-steal, several server names, other transports and socket options", "path": []string{source, f}}}
	}
	return nil
}

// CatalogGates is shared by binding creation and host creation. The caller
// supplies the profile snapshot already locked in its transaction, plus the
// node's occupied adapter rows from that same snapshot.
func CatalogGates(node string, id uuid.UUID, p sqlcgen.HostProfileRow, rows []sqlcgen.OccupiedAdaptersRow) error {
	return catalogGates(node, id, p, rows)
}
