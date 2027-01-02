package main

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// Exercise only the filesystem helper on a disposable tree. No bootstrap,
// service, package or kernel changes are made.
func TestAWGUnitPrivacy(t *testing.T) {
	bash := needBash(t)
	root := t.TempDir()
	helper := shellFunc(t, "bootstrap-amneziawg.sh", "awg_unit_privacy")
	run := func(mode string, ok bool) {
		t.Helper()
		cmd := exec.Command(bash, "-c", "set -euo pipefail\n"+helper+"\nawg_unit_privacy \"$1\" \"$2\"", "test", root, mode)
		cmd.Env = []string{"PATH=/usr/bin:/bin"}
		if err := cmd.Run(); (err == nil) != ok {
			t.Fatalf("unexpected %s result: %v", mode, err)
		}
	}
	run("install", true)
	run("install", true)
	path := func(iface string) string {
		return filepath.Join(root, "awg-quick@"+iface+".service.d", "90-iceslab-awg-privacy.conf")
	}
	for _, iface := range []string{"awg0", "awg3"} {
		data, err := os.ReadFile(path(iface))
		if err != nil || !bytes.Equal(data, []byte("# Managed by IceSLab AWG\n[Service]\nStandardOutput=null\nStandardError=null\n")) {
			t.Fatal("incorrect output policy")
		}
	}
	entries, err := os.ReadDir(root)
	if err != nil || len(entries) != 2 {
		t.Fatal("changed unrelated unit")
	}
	first, second := path("awg0"), path("awg3")
	if err := os.WriteFile(second, []byte("local"), 0600); err != nil {
		t.Fatal(err)
	}
	run("install", false)
	run("remove", true)
	run("remove", true)
	if _, err := os.Lstat(first); !os.IsNotExist(err) {
		t.Fatal("managed file remains")
	}
	if err := os.Symlink(filepath.Dir(second), filepath.Dir(first)); err != nil {
		t.Fatal(err)
	}
	run("install", false)
	run("remove", false)
	if data, err := os.ReadFile(second); err != nil || string(data) != "local" {
		t.Fatal("local change overwritten")
	}
}
