//go:build linux

package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestHysteriaRuntimeConfigLinux(t *testing.T) {
	dir := t.TempDir()
	unit := filepath.Join(dir, "hysteria.service")
	envFile := filepath.Join(dir, "node-env.block")
	const configPath = "/run/iceslab-hysteria/config.yaml"
	sectionLines := func(body, wantSection string) map[string]bool {
		lines := make(map[string]bool)
		section := ""
		for _, line := range strings.Split(body, "\n") {
			line = strings.TrimSpace(line)
			if strings.HasPrefix(line, "[") && strings.HasSuffix(line, "]") {
				section = line
				continue
			}
			if section == wantSection && line != "" {
				lines[line] = true
			}
		}
		return lines
	}
	bin := stubs(t, map[string]string{"systemctl": "exit 0\n"})
	bootstrap := readScript(t, "bootstrap-hysteria.sh")
	if !strings.Contains(bootstrap, "\nHYSTERIA_CONFIG_PATH="+configPath+"\n") {
		t.Error("managed Hysteria bootstrap must not store a candidate across reboot")
	}
	writeUnit := fnBody(t, bootstrap, "write_unit")
	wireEnv := fnBody(t, readScript(t, "bootstrap-hysteria.sh"), "wire_env")
	prog := "set -euo pipefail\n" +
		"log() { :; }\nwarn() { :; }\n" +
		"mkdir() { :; }\n" +
		"NODE_ENV_OUT='" + envFile + "'\n" +
		"node_env_keep() { if [ \"$1\" = HYSTERIA_STATS_SECRET ]; then printf fixture-secret; else printf '%s' \"$2\"; fi; }\n" +
		"node_env_block() { printf '%s\\n' \"$@\" >\"$NODE_ENV_OUT\"; }\n" +
		"INSTALL_PATH=/usr/local/bin/hysteria\n" +
		"HYSTERIA_CONFIG_PATH='" + configPath + "'\n" +
		"HYSTERIA_UNIT='" + unit + "'\n" +
		writeUnit + "\nwrite_unit\n" +
		wireEnv + "\nwire_env\n"
	if out, err := runBash(t, bin, prog); err != nil {
		t.Fatalf("write_unit/wire_env: %v\n%s", err, out)
	}
	unitBody, err := os.ReadFile(unit)
	if err != nil {
		t.Fatal(err)
	}
	envBody, err := os.ReadFile(envFile)
	if err != nil {
		t.Fatal(err)
	}
	wantCondition := "ConditionPathExists=" + configPath
	wantExec := "ExecStart=/usr/local/bin/hysteria server -c " + configPath
	wantEnv := "HYSTERIA_CONFIG=" + configPath
	unitText := string(unitBody)
	unitSection := sectionLines(unitText, "[Unit]")
	serviceSection := sectionLines(unitText, "[Service]")
	if !unitSection["BindsTo=iceslab-node.service"] || unitSection["After=network-online.target iceslab-node.service"] == false ||
		!unitSection[wantCondition] || !serviceSection[wantExec] {
		t.Fatalf("unit does not use %s for both ConditionPathExists and ExecStart:\n%s", configPath, unitBody)
	}
	if !strings.Contains(string(envBody), wantEnv) {
		t.Fatalf("wire_env does not use %s:\n%s", configPath, envBody)
	}
	if strings.Contains(string(unitBody), "/etc/hysteria/config.yaml") || strings.Contains(string(envBody), "/etc/hysteria/config.yaml") {
		t.Fatal("runtime unit/env still contain the legacy Hysteria config path")
	}

	raw, err := os.ReadFile(installerPath)
	if err != nil {
		t.Fatal(err)
	}
	installer := string(raw)
	if !strings.Contains(installer, "echo \""+wantEnv+"\"") {
		t.Error("legacy agent configuration does not match the installed unit")
	}
	if strings.Contains(installer, "ConditionPathExists=/etc/hysteria/config.yaml") || strings.Contains(installer, "ExecStart=/usr/local/bin/hysteria server -c /etc/hysteria/config.yaml") {
		t.Fatal("legacy installer still writes the old Hysteria config path")
	}
	if !strings.Contains(installer, wantCondition) || !strings.Contains(installer, wantExec) {
		t.Fatal("legacy installer does not use the runtime Hysteria config path")
	}
	legacyMarker := strings.Index(installer, "ConditionPathExists="+configPath)
	if legacyMarker < 0 {
		t.Fatal("legacy Hysteria unit block is missing")
	}
	legacyStart := strings.LastIndex(installer[:legacyMarker], "[Unit]")
	legacyEndRel := strings.Index(installer[legacyMarker:], "\nEOF")
	if legacyStart < 0 || legacyEndRel < 0 {
		t.Fatal("could not isolate legacy Hysteria unit block")
	}
	legacyText := installer[legacyStart : legacyMarker+legacyEndRel]
	legacyUnit := sectionLines(legacyText, "[Unit]")
	if !legacyUnit["BindsTo=iceslab-node.service"] || !legacyUnit["After=network-online.target iceslab-node.service"] || !legacyUnit[wantCondition] {
		t.Fatal("legacy Hysteria unit lacks the required node binding or config condition")
	}
	agentMarker := strings.Index(installer, "UNIT=/etc/systemd/system/iceslab-node.service")
	if agentMarker < 0 {
		t.Fatal("legacy node-agent unit is missing")
	}
	agentStartRel := strings.Index(installer[agentMarker:], "[Unit]")
	agentEndRel := strings.Index(installer[agentMarker+agentStartRel:], "\nEOF")
	if agentStartRel < 0 || agentEndRel < 0 {
		t.Fatal("could not isolate legacy node-agent unit block")
	}
	agentText := installer[agentMarker+agentStartRel : agentMarker+agentStartRel+agentEndRel]
	agentService := sectionLines(agentText, "[Service]")
	if !agentService["RuntimeDirectory=iceslab-hysteria"] || !agentService["RuntimeDirectoryPreserve=no"] {
		t.Fatal("legacy node-agent unit lacks the Hysteria runtime directory policy")
	}
}
