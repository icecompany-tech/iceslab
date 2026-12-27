package mirror

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/snapshot"
)

func TestRetentionWarningUsesCurrentConfirmation(t *testing.T) {
	start := time.Date(2026, 1, 1, 14, 0, 0, 0, time.UTC)
	clock := &retentionClock{now: start}
	m := New(clock)
	if state := m.State(); state.Expiring || !state.ExpiresAt.IsZero() {
		t.Fatal("empty mirror advertised a retention deadline", state)
	}
	// A publisher clock in the future must not postpone the warning.
	if err := m.install("v", snapshot.Snapshot{BuiltAt: start.Add(2 * retention)}, nil, start, readAfterRequest, nil); err != nil {
		t.Fatal(err)
	}
	clock.now = start.Add(retention - retentionWarning - time.Nanosecond)
	if s := m.State(); s.Expiring || s.Alarm != "" || !s.ExpiresAt.Equal(start.Add(retention)) {
		t.Fatal("unexpected warning before the threshold", s)
	}
	clock.now = clock.now.Add(time.Nanosecond)
	if s := m.State(); !s.Expiring || s.Alarm != warningMessage || !s.CheckedAt.Equal(start) || s.Fingerprint != "v" {
		t.Fatal("stale mirror lost its data or warning", s)
	}
	if err := m.confirmAt("other", clock.now, readAfterRequest, nil); !errors.Is(err, ErrSnapshotSuperseded) || !m.State().Expiring {
		t.Fatal("unrelated response cleared warning", err)
	}
	if err := m.confirmAt("v", clock.now, readAfterRequest, nil); err != nil {
		t.Fatal(err)
	}
	if s := m.State(); s.Expiring || s.Alarm != "" || !s.CheckedAt.Equal(clock.now) || !s.ReceivedAt.Equal(start) {
		t.Fatal("unchanged data with fresh proof has wrong age", s)
	}
	clock.now = clock.now.Add(retention)
	if s := m.State(); s.Expiring || !s.ExpiresAt.IsZero() || s.Fingerprint != "" || s.Alarm != ErrSnapshotExpired.Error() {
		t.Fatal("expired snapshot reported a live deadline", s)
	}
}

func Test304ClearsAlarmOnlyAfterCompatibleConfirmation(t *testing.T) {
	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	clock := &retentionClock{now: start}
	m := New(clock)
	if err := m.Apply("v", snapshot.Snapshot{}, nil); err != nil {
		t.Fatal(err)
	}
	clock.now = start.Add(retention - retentionWarning)
	var format string
	var proof bool
	client := &http.Client{Transport: proofTransport(func(r *http.Request) (*http.Response, error) {
		w := httptest.NewRecorder()
		w.Header().Set("ETag", `"v"`)
		if format != "" {
			w.Header().Set(snapshot.FormatHeader, format)
		}
		if proof {
			w.Header().Set(snapshot.ReadProofHeader, r.Header.Get(snapshot.ReadProofHeader))
		}
		w.WriteHeader(http.StatusNotModified)
		return w.Result(), nil
	})}
	puller := NewPuller(client, "https://snapshot.test", m, slog.Default())
	format, proof = "3", true
	if err := puller.Once(t.Context()); !errors.Is(err, snapshot.ErrUnknownFormat) {
		t.Fatalf("accepted incompatible 304: %v", err)
	}
	first := m.State()
	if !first.Expiring || first.Alarm == warningMessage || !first.CheckedAt.Equal(start) {
		t.Fatal("incompatible response changed freshness or masked format alarm", first)
	}
	format, proof = "", false
	if err := puller.Once(t.Context()); err != nil || m.State().Alarm != first.Alarm {
		t.Fatal("unconfirmed 304 changed the alarm", err)
	}
	proof = true
	if err := puller.Once(t.Context()); err != nil {
		t.Fatal(err)
	}
	if s := m.State(); s.Expiring || s.Alarm != "" || !s.CheckedAt.Equal(clock.now) {
		t.Fatal("compatible confirmed snapshot still has an alarm", s)
	}
}

func TestLate304CannotDismissNewFormatAlarm(t *testing.T) {
	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	clock := &retentionClock{now: start}
	m := New(clock)
	if err := m.Apply("old", snapshot.Snapshot{}, nil); err != nil {
		t.Fatal(err)
	}
	clock.now = start.Add(24 * time.Hour)
	started, release := make(chan struct{}), make(chan struct{})
	client := &http.Client{Transport: proofTransport(func(r *http.Request) (*http.Response, error) {
		close(started)
		<-release
		w := httptest.NewRecorder()
		w.Header().Set("ETag", `"old"`)
		w.Header().Set(snapshot.FormatHeader, "1")
		w.Header().Set(snapshot.ReadProofHeader, r.Header.Get(snapshot.ReadProofHeader))
		w.WriteHeader(http.StatusNotModified)
		return w.Result(), nil
	})}
	done := make(chan error, 1)
	go func() { done <- NewPuller(client, "https://snapshot.test", m, slog.Default()).Once(t.Context()) }()
	<-started
	_, gen, _ := m.pollBase()
	err := m.install("new", snapshot.Snapshot{}, snapshot.ErrUnknownFormat, clock.now, readAfterRequest, &gen)
	close(release)
	if !errors.Is(err, snapshot.ErrUnknownFormat) {
		t.Fatal(err)
	}
	if err := <-done; !errors.Is(err, ErrSnapshotSuperseded) {
		t.Fatal("a late 304 reconfirmed an older observation", err)
	}
	if s := m.State(); s.Fingerprint != "old" || s.Alarm == "" || !s.CheckedAt.Equal(start) {
		t.Fatal("format alarm or original deadline lost", s)
	}
}

type installClock func() time.Time

func (clock installClock) Now() time.Time { return clock() }

func TestFullBuildMustStillBeFreshAtPublication(t *testing.T) {
	at := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	calls := 0
	m := New(installClock(func() time.Time {
		calls++
		if calls == 1 {
			return at
		}
		return at.Add(retention)
	}))
	err := m.install("obsolete", snapshot.Snapshot{}, nil, at, readAfterRequest, nil)
	if !errors.Is(err, ErrSnapshotExpired) || m.Fingerprint() != "" {
		t.Fatalf("published a build whose proof expired while indexing: %v", err)
	}
}

func TestPullerLogsRetentionWarningOnce(t *testing.T) {
	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	clock := &retentionClock{now: start}
	m := New(clock)
	if err := m.Apply("v", snapshot.Snapshot{}, nil); err != nil {
		t.Fatal(err)
	}
	clock.now = start.Add(retention - retentionWarning)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	polls := 0
	client := &http.Client{Transport: proofTransport(func(r *http.Request) (*http.Response, error) {
		res := httptest.NewRecorder()
		res.Header().Set("ETag", `"v"`)
		// A legacy 304 without a fresh proof cannot reset the deadline.
		polls++
		if polls == 3 {
			cancel()
		}
		res.WriteHeader(http.StatusNotModified)
		return res.Result(), nil
	})}
	var log bytes.Buffer
	NewPuller(client, "https://snapshot.test", m, slog.New(slog.NewJSONHandler(&log, nil))).Run(ctx)
	if polls != 3 || bytes.Count(log.Bytes(), []byte(warningMessage)) != 1 {
		t.Fatalf("polls=%d, warning log=%s", polls, log.String())
	}
}
