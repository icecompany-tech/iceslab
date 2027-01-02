package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// Extract only the refusal and the pre-start probe. Never run an installer.
func TestAWGDeviceInstallGuard(t *testing.T) {
	bash := needBash(t)
	root := t.TempDir()
	marker := filepath.Join(root, "device-scope.json")
	bin := filepath.Join(root, "node")
	const scope = "/etc/amnezia/amneziawg/device-scope.json"
	const capability = "supports-awg-device-journal-v1"
	if coreFile([]string{capability}) != nil || coreFile([]string{capability, "extra"}) == nil {
		t.Fatal("inconsistent device journal probe")
	}
	blob, err := os.ReadFile(installerPath)
	if err != nil {
		t.Fatal(err)
	}
	source := string(blob)
	early, _, ok := strings.Cut(source, "\nhandover_to_ref \"")
	if !ok {
		t.Fatal("installer ref handover missing")
	}
	guard := func(s string) string {
		t.Helper()
		_, tail, found := strings.Cut(s, "if [[ -e "+scope)
		if !found {
			t.Fatal("guard missing before destructive action")
		}
		end := strings.Index(tail, "done\n")
		if end < 0 {
			t.Fatal("journal checks missing")
		}
		return "fail(){ exit 23; }\n" + strings.ReplaceAll("if [[ -e "+scope+tail[:end+4], filepath.Dir(scope), root)
	}
	removal := shellFunc(t, "bootstrap-amneziawg.sh", "remove_core")
	before, _, found := strings.Cut(removal, "local up=")
	if !found {
		t.Fatal("AWG removal changed")
	}
	var probe string
	for _, line := range strings.Split(source, "\n") {
		if strings.HasPrefix(line, "ExecStartPre=:/bin/sh -ec '") && strings.Contains(line, capability) {
			probe = strings.TrimSuffix(strings.TrimPrefix(line, "ExecStartPre=:/bin/sh -ec '"), "'")
		}
	}
	if !strings.Contains(probe, scope) || !strings.Contains(probe, "/usr/local/bin/iceslab-node core-file "+capability) {
		t.Fatal("missing device preflight")
	}
	probe = strings.NewReplacer("\\$", "$", filepath.Dir(scope), root, "/usr/local/bin/iceslab-node", bin).Replace(probe)
	run := func(script string, want int) {
		t.Helper()
		cmd := exec.Command(bash, "-ec", "grep_error(){ return 2; }\n"+script)
		cmd.Env = []string{"PATH=/usr/bin:/bin", "NODE_PAYLOAD=unused"}
		_ = cmd.Run()
		if cmd.ProcessState == nil || cmd.ProcessState.ExitCode() != want {
			t.Fatalf("wrong guard outcome, want %d", want)
		}
	}
	install, remove := guard(early), guard(before)
	run(install, 0)
	run(remove, 0)
	run(probe, 0)
	if err := os.WriteFile(bin, []byte("#!/bin/sh\nexit 1\n"), 0700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"awg0", "awg3"} {
		path := filepath.Join(root, name+".state.json")
		for _, data := range []struct {
			body   string
			legacy bool
		}{{"{}", true}, {"{\n  \"deviceJournal\": \"fixture\"\n}", false}} {
			if err := os.WriteFile(path, []byte(data.body), 0600); err != nil {
				t.Fatal(err)
			}
			if data.legacy {
				run(install, 0)
				run(remove, 0)
				run(probe, 0)
			} else {
				run(install, 23)
				run(remove, 23)
				run(probe, 1)
			}
		}
		if err := os.WriteFile(path, []byte("{}"), 0600); err != nil {
			t.Fatal(err)
		}
		for _, test := range []struct {
			script string
			want   int
		}{{install, 23}, {remove, 23}, {probe, 1}} {
			// Simulate grep status 2 on an otherwise valid legacy file, also as root.
			run(strings.ReplaceAll(test.script, "/usr/bin/grep", "grep_error"), test.want)
		}
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(marker, []byte("{}"), 0600); err != nil {
		t.Fatal(err)
	}
	run(install, 23)
	run(remove, 23)
	for _, test := range []struct {
		body string
		code int
	}{{"exit 1", 1}, {"test -z \"${NODE_PAYLOAD+x}\" && test \"$*\" = 'core-file " + capability + "'", 0}} {
		if err := os.WriteFile(bin, []byte("#!/bin/sh\n"+test.body+"\n"), 0700); err != nil {
			t.Fatal(err)
		}
		run(probe, test.code)
	}
	// A compatible agent must still be held back until both slots can
	// be read. The first slot alone is not a complete preflight.
	for _, iface := range []string{"awg0", "awg3"} {
		if err := os.WriteFile(filepath.Join(root, iface+".state.json"), []byte("{\"deviceJournal\":\"fixture\"}"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	run(probe, 0)
	checkSecond := "probe_grep(){ case \"$*\" in *awg3.state.json) return 2;; esac; /usr/bin/grep \"$@\"; }\n"
	run(checkSecond+strings.ReplaceAll(probe, "/usr/bin/grep", "probe_grep"), 1)
}
