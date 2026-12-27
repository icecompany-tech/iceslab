package amneziawg

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/icecompany-tech/iceslab/apps/node/internal/core"
)

func TestAdapterGetStatsAggregatesMultiDeviceDeltas(t *testing.T) {
	const owner, neighbor = "alice", "bob"
	const awgBin = "synthetic-awg-stats"
	phone := UserDevice{DeviceID: "phone", PublicKey: testWGPubKeyA, AllowedIP: "10.66.66.42/32"}
	laptop := UserDevice{DeviceID: "laptop", PublicKey: testWGPubKeyB, AllowedIP: "10.66.66.43/32"}
	other := UserDevice{PublicKey: testWGPubKeyC, AllowedIP: "10.66.66.44/32"}

	var dump string
	var dumpCalls int
	a := New(Config{
		Inbound:     validInbound(),
		ConfigPath:  filepath.Join(t.TempDir(), "awg0.conf"),
		AwgBin:      awgBin,
		MultiDevice: true,
		runCmd: func(_ context.Context, name string, args ...string) ([]byte, error) {
			if name != awgBin || !slices.Equal(args, []string{"show", "awg0", "dump"}) {
				t.Fatal("unexpected command in AWG stats fixture")
			}
			dumpCalls++
			return []byte(dump), nil
		},
	}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err := a.Start(t.Context()); err != nil {
		t.Fatal("could not start the synthetic AWG adapter")
	}
	if err := a.SyncUserDevices(UserDeviceSet{UserID: owner, Version: 1, Devices: []UserDevice{phone, laptop}}); err != nil {
		t.Fatal("could not configure both owner devices")
	}
	if err := a.AddUser(core.User{UserID: neighbor, AmneziaWGPublicKey: other.PublicKey, AmneziaWGAllowedIP: other.AllowedIP}); err != nil {
		t.Fatal("could not configure the neighboring peer")
	}

	type sample struct {
		device UserDevice
		rx, tx int64
	}
	poll := func(phase string, wantOwner, wantNeighbor peerCounters, samples ...sample) {
		t.Helper()
		lines := []string{"(none)\t(none)\t51820\toff"}
		for _, s := range samples {
			lines = append(lines, fmt.Sprintf("%s\t(none)\t(none)\t%s\t0\t%d\t%d\toff",
				s.device.PublicKey, s.device.AllowedIP, s.rx, s.tx))
		}
		dump = strings.Join(lines, "\n") + "\n"
		before := dumpCalls
		stats, err := a.GetStats()
		if err != nil || stats == nil {
			t.Fatalf("%s: GetStats did not return a sample", phase)
		}
		if dumpCalls != before+1 || stats.NoData || stats.Cumulative {
			t.Fatalf("%s: expected one AWG dump and a delta sample", phase)
		}
		got := make(map[string]core.UserStats, len(stats.Users))
		for _, u := range stats.Users {
			got[u.UserID] = u
		}
		if len(stats.Users) != 2 || len(got) != 2 {
			t.Fatalf("%s: expected exactly one row per owner", phase)
		}
		for _, expected := range []struct {
			user  string
			delta peerCounters
		}{{owner, wantOwner}, {neighbor, wantNeighbor}} {
			row, ok := got[expected.user]
			if !ok || row.BytesIn != expected.delta.rx || row.BytesOut != expected.delta.tx {
				t.Errorf("%s: %s delta = %d/%d, want %d/%d", phase, expected.user,
					row.BytesIn, row.BytesOut, expected.delta.rx, expected.delta.tx)
			}
		}
		if in, out := wantOwner.rx+wantNeighbor.rx, wantOwner.tx+wantNeighbor.tx; stats.TotalBytesIn != in || stats.TotalBytesOut != out {
			t.Errorf("%s: totals = %d/%d, want %d/%d", phase, stats.TotalBytesIn, stats.TotalBytesOut, in, out)
		}
	}

	poll("first sight", peerCounters{}, peerCounters{},
		sample{phone, 10000, 200}, sample{laptop, 4000, 900}, sample{other, 7000, 2600})
	poll("cumulative growth", peerCounters{rx: 48, tx: 42}, peerCounters{rx: 5, tx: 9},
		sample{other, 7005, 2609}, sample{laptop, 4011, 925}, sample{phone, 10037, 217})
	poll("single device reset", peerCounters{rx: 27, tx: 10}, peerCounters{rx: 14, tx: 13},
		sample{phone, 8, 3}, sample{laptop, 4030, 932}, sample{other, 7019, 2622})

	if err := a.RevokeUserDevice(owner, phone.DeviceID, 2); err != nil {
		t.Fatal("could not revoke the phone while leaving the laptop")
	}
	// A stale AWG answer still naming the revoked peer must not bill it.
	// The laptop and the neighboring peer both keep their previous baselines.
	poll("revoked device still present in dump", peerCounters{rx: 17, tx: 28}, peerCounters{rx: 6, tx: 23},
		sample{phone, 900000, 810000}, sample{laptop, 4047, 960}, sample{other, 7025, 2645})
	poll("revoked device absent from dump", peerCounters{rx: 1, tx: 12}, peerCounters{rx: 10, tx: 2},
		sample{other, 7035, 2647}, sample{laptop, 4048, 972})
}

func TestDeviceStatsSerializeDumps(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	var calls atomic.Int32
	a := newMultiDeviceTestAdapter(t, filepath.Join(t.TempDir(), "awg0.conf"))
	if err := a.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := a.SyncUserDevices(UserDeviceSet{UserID: "alice", Version: 1, Devices: []UserDevice{{DeviceID: "phone", PublicKey: testWGPubKeyA, AllowedIP: "10.66.66.42"}}}); err != nil {
		t.Fatal(err)
	}
	a.cfg.AwgBin = "fixture"
	a.cfg.runCmd = func(context.Context, string, ...string) ([]byte, error) {
		n := calls.Add(1)
		if n == 1 {
			close(started)
			<-release
		}
		return []byte(fmt.Sprintf("server\n%s (none) (none) 10.66.66.42/32 0 %d %d off\n", testWGPubKeyA, n*100, n*10)), nil
	}
	out := make(chan *core.Stats, 2)
	poll := func() {
		stats, err := a.GetStats()
		if err != nil {
			out <- nil
			return
		}
		out <- stats
	}
	go poll()
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		close(release)
		t.Fatal("initial dump did not run")
	}
	go poll()
	select {
	case <-out:
		close(release)
		t.Fatal("a later dump overtook the initial sample")
	case <-time.After(50 * time.Millisecond):
	}
	close(release)
	var rx, tx int64
	for range 2 {
		sample := <-out
		if sample == nil || sample.NoData {
			t.Fatal("missing stats")
		}
		rx += sample.TotalBytesIn
		tx += sample.TotalBytesOut
	}
	if rx != 100 || tx != 10 || calls.Load() != 2 {
		t.Fatal("overlapping polls billed the wrong deltas")
	}
}
