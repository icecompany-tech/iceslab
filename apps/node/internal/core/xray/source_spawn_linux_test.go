//go:build linux

package xray

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestSourceSpawnRejectsChangedPublicationOrBinary(t *testing.T) {
	for _, changed := range []string{"config file", "binary file", "publication ticket", "pending write"} {
		t.Run(changed, func(t *testing.T) {
			dir := t.TempDir()
			config := filepath.Join(dir, "config.json")
			binary := filepath.Join(dir, "xray")
			blob, executable := []byte("{}"), []byte("synthetic executable")
			write := func(path string, contents []byte, mode os.FileMode) {
				t.Helper()
				if err := os.WriteFile(path, contents, mode); err != nil {
					t.Fatal("cannot prepare spawn fixture")
				}
			}
			write(config, blob, 0o600)
			write(binary, executable, 0o700)
			publication, err := sealSourcePublication(config, blob)
			if err != nil {
				t.Fatal("cannot seal fixture configuration")
			}
			info, err := os.Stat(binary)
			stamp, ok := stampSourceFile(info)
			if err != nil || !ok {
				t.Fatal("cannot seal fixture binary")
			}
			supervisor := &sourceSupervisor{executable: stamp}
			supervisor.publication.Store(publication)
			supervisor.respawn.Store(&sourceRespawn{publication: publication})
			if supervisor.checkSourceSpawn(t.Context(), config, binary) != nil {
				t.Fatal("unchanged supervisor retry was denied")
			}

			replace := func(path string, contents []byte, mode os.FileMode) {
				t.Helper()
				next := filepath.Join(dir, "replacement")
				write(next, contents, mode)
				if err := os.Rename(next, path); err != nil {
					t.Fatal("cannot replace spawn fixture")
				}
			}
			switch changed {
			case "config file":
				replace(config, blob, 0o600)
			case "binary file":
				replace(binary, executable, 0o700)
			case "publication ticket":
				next := *publication
				supervisor.publication.Store(&next)
			case "pending write":
				supervisor.publication.Store(nil)
			}
			if err := supervisor.checkSourceSpawn(t.Context(), config, binary); !errors.Is(err, errSourceGate) {
				t.Fatal("the supervisor accepted a changed startup identity after backoff")
			}
		})
	}
}
