package amneziawg

import (
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Exercise the real exec path with local stand-ins. No interface is touched.
func TestAWGSyncPipe(t *testing.T) {
	dir := t.TempDir()
	script := func(name, body string) string {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte("#!/bin/sh\nset -eu\n"+body+"\n"), 0700); err != nil {
			t.Fatal("prepare synthetic command")
		}
		return path
	}
	strip := script("strip", `test "$#" = 2
test "$1" = strip
echo synthetic-warning >&2
case "$SYNTH_ACTION" in
 empty) exit 0 ;;
 fail) cat "$2"; exit 1 ;;
esac
cat "$2"`)
	sync := script("sync", `test "$#" = 3
test "$1" = syncconf
test "$2" = awg0
test "$3" = /proc/self/fd/0
test -p "$3"
cmp -s "$3" "$SYNTH_CONFIG"
touch "$SYNTH_MARKER"
if [ "$SYNTH_ACTION" = reject ]; then cat "$SYNTH_CONFIG" >&2; exit 2; fi`)
	path := filepath.Join(dir, "input")
	if err := os.WriteFile(path, []byte(strings.Repeat("synthetic-marker\n", 16384)), 0600); err != nil {
		t.Fatal("prepare synthetic input")
	}
	t.Setenv("SYNTH_CONFIG", path)
	t.Setenv("TMPDIR", filepath.Join(dir, "missing"))
	a := New(Config{ConfigPath: path, AwgQuickBin: strip, AwgBin: sync}, slog.New(slog.DiscardHandler))
	for _, tc := range []struct {
		name             string
		invoked, success bool
	}{{"large", true, true}, {"empty", false, false}, {"fail", false, false}, {"reject", true, false}} {
		t.Run(tc.name, func(t *testing.T) {
			marker := filepath.Join(dir, tc.name+".done")
			t.Setenv("SYNTH_MARKER", marker)
			t.Setenv("SYNTH_ACTION", tc.name)
			err := a.syncconf(t.Context(), "awg0")
			if (err == nil) != tc.success || awgCommandErrorContains(err, "synthetic-marker") {
				t.Fatal("unexpected command result or output leak")
			}
			if _, statErr := os.Stat(marker); (statErr == nil) != tc.invoked {
				t.Fatal("unexpected invocation")
			}
		})
	}
}
