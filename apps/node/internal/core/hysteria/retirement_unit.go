package hysteria

import (
	"context"
	"strings"
	"time"
)

const managedRuntimeConfig = "/run/iceslab-hysteria/config.yaml"

// RetirementConfirmed is deliberately stricter than Idle. An older unit
// may stop successfully yet start again from another YAML after a reboot.
// In that case ordinary reconciliation remains available, but the node
// cannot certify itself for a dedicated reservation.
func (a *Adapter) RetirementConfirmed(ctx context.Context) bool {
	a.mu.RLock()
	defer a.mu.RUnlock()
	if a.cfg.ServiceUnit == "" {
		return a.proc == nil && a.cfg.ConfigPath == "" && a.cfg.BinaryPath == ""
	}
	if !a.idled || unitName(a.cfg.ServiceUnit) != "hysteria.service" || a.cfg.ConfigPath != managedRuntimeConfig {
		return false
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	unit, err := a.cfg.CmdOutput(ctx, "systemctl", "cat", "--no-pager", "hysteria.service")
	if err != nil || !managedRetirementUnit(string(unit)) {
		return false
	}
	// Do not trust files on disk if the manager still runs another
	// generation of the unit. Never log unit fragments or their contents.
	status, err := a.cfg.CmdOutput(ctx, "systemctl", "show", "--property=LoadState,ActiveState,NeedDaemonReload", "hysteria.service")
	if err != nil || !sameProperties(status, "LoadState=loaded", "ActiveState=inactive", "NeedDaemonReload=no") {
		return false
	}
	owner, err := a.cfg.CmdOutput(ctx, "systemctl", "show", "--property=RuntimeDirectory,RuntimeDirectoryPreserve,NeedDaemonReload", "iceslab-node.service")
	return err == nil && sameProperties(owner, "RuntimeDirectory=iceslab-hysteria", "RuntimeDirectoryPreserve=no", "NeedDaemonReload=no")
}

func sameProperties(output []byte, expected ...string) bool {
	lines := strings.Split(strings.TrimSpace(string(output)), "\n")
	if len(lines) != len(expected) {
		return false
	}
	missing := make(map[string]bool, len(expected))
	for _, line := range expected {
		missing[line] = true
	}
	for _, line := range lines {
		delete(missing, line)
	}
	return len(missing) == 0
}

// Accept only the managed directives, including their sections. Treat
// overrides, resets and line continuations as unknown, not substitutions.
func managedRetirementUnit(unit string) bool {
	want := map[string]string{
		"ConditionPathExists": "[Unit]" + managedRuntimeConfig,
		"BindsTo":             "[Unit]iceslab-node.service",
		"After":               "[Unit]network-online.target iceslab-node.service",
		"ExecStart":           "[Service]/usr/local/bin/hysteria server -c " + managedRuntimeConfig,
	}
	section := ""
	for _, raw := range strings.Split(unit, "\n") {
		line := strings.TrimSpace(raw)
		if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, ";") {
			continue
		}
		if strings.HasSuffix(line, "\\") {
			return false
		}
		if strings.HasPrefix(line, "[") {
			section = line
			continue
		}
		key, value, ok := strings.Cut(line, "=")
		if !ok {
			return false
		}
		key = strings.TrimSpace(key)
		switch key {
		case "ConditionPathExists", "BindsTo", "After", "ExecStart":
			if want[key] != section+strings.TrimSpace(value) {
				return false
			}
			delete(want, key)
		default:
			if strings.HasPrefix(key, "Exec") || strings.HasPrefix(key, "Condition") {
				return false
			}
		}
	}
	return len(want) == 0
}
