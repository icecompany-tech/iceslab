package main

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"testing"
	"testing/synctest"
)

func TestRunFleetSeparatesAndCleansGeoStore(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		paths := make(chan [2]string, 2)
		prepare := func(_ nodeSpec, inbounds string) (nodeRunner, error) {
			geoPath := geoStorePath(inbounds)
			if err := os.MkdirAll(geoPath, 0o700); err != nil {
				return nil, fmt.Errorf("create Geo store: %w", err)
			}
			if err := os.WriteFile(inbounds, []byte("inbounds"), 0o600); err != nil {
				return nil, fmt.Errorf("write inbound store: %w", err)
			}
			if err := os.WriteFile(filepath.Join(geoPath, "geosite.dat"), []byte("geo"), 0o600); err != nil {
				return nil, fmt.Errorf("write Geo file: %w", err)
			}
			paths <- [2]string{inbounds, geoPath}
			return func(ctx context.Context) error {
				<-ctx.Done()
				return nil
			}, nil
		}

		done := make(chan error, 1)
		go func() {
			done <- runFleet(ctx, []nodeSpec{{Name: "geo-node-0"}, {Name: "geo-node-1"}}, nil, slog.New(slog.DiscardHandler), prepare)
		}()
		var got [2][2]string
		for i := range got {
			select {
			case got[i] = <-paths:
			case err := <-done:
				t.Fatalf("fleet stopped during setup: %v", err)
			}
		}
		if got[0][0] == got[0][1] || got[1][0] == got[1][1] || got[0][1] == got[1][1] {
			t.Fatalf("Geo paths are not separate: %q, %q", got[0][1], got[1][1])
		}
		for _, pair := range got {
			if filepath.Dir(pair[0]) != filepath.Dir(pair[1]) {
				t.Fatalf("inbound and Geo paths are not siblings: %q, %q", pair[0], pair[1])
			}
		}
		cancel()
		if err := <-done; err != nil {
			t.Fatal(err)
		}
		for _, pair := range got {
			if _, err := os.Stat(pair[0]); !os.IsNotExist(err) {
				t.Fatalf("inbound store remains: %v", err)
			}
			if _, err := os.Stat(pair[1]); !os.IsNotExist(err) {
				t.Fatalf("Geo store remains: %v", err)
			}
		}
	})
}
