package main

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"testing"
	"testing/synctest"
)

func TestSynthAWGAbsentMarker(t *testing.T) {
	if !synthAWGAbsent() {
		t.Fatal("synthetic xray-only agent must advertise absent AWG")
	}
}

func TestGeoStorePathIsSeparateFromInboundStore(t *testing.T) {
	inbounds := filepath.Join(t.TempDir(), "node-0", "inbounds.json")
	if got, want := geoStorePath(inbounds), filepath.Join(filepath.Dir(inbounds), "geo"); got != want {
		t.Fatalf("geo store path %q, want %q", got, want)
	}
	if got := geoStorePath(inbounds); got == inbounds {
		t.Fatal("geo store must not reuse the inbound store file")
	}
}

func TestFleetWaitsBeforeStoreCleanup(t *testing.T) {
	failure := errors.New("synthetic node failure")
	for _, tc := range []struct {
		name string
		want error
	}{
		{"cancel", nil},
		{"prepare error", failure},
		{"server error", failure},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				stopping := make(chan string)
				release := make(chan struct{})
				prepare := func(node nodeSpec, path string) (nodeRunner, error) {
					if node.Name == "slow" {
						return func(ctx context.Context) error {
							<-ctx.Done()
							stopping <- path
							<-release
							return nil
						}, nil
					}
					if tc.name == "prepare error" {
						return nil, failure
					}
					return func(context.Context) error {
						if tc.name == "cancel" {
							cancel()
						}
						return tc.want
					}, nil
				}

				done := make(chan error, 1)
				go func() {
					nodes := []nodeSpec{{Name: "slow"}, {Name: "trigger"}}
					done <- runFleet(ctx, nodes, nil, slog.New(slog.DiscardHandler), prepare)
				}()

				path := <-stopping
				synctest.Wait()
				if len(done) != 0 {
					t.Error("fleet returned while server was still stopping")
				}
				if err := os.WriteFile(path, []byte("{}"), 0o600); err != nil {
					t.Errorf("store unavailable during shutdown: %v", err)
				}
				close(release)
				if err := <-done; !errors.Is(err, tc.want) {
					t.Errorf("runFleet returned %v, want %v", err, tc.want)
				}
				root := filepath.Dir(filepath.Dir(path))
				if _, err := os.Stat(root); !errors.Is(err, os.ErrNotExist) {
					t.Errorf("store root after shutdown: stat error = %v, want not exist", err)
				}
			})
		})
	}
}
