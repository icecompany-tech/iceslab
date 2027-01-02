package mirror

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/snapshot"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/contract"
)

func TestOlderSourceProofCannotUndoRevocation(t *testing.T) {
	at := time.Date(2026, 12, 4, 0, 0, 0, 0, time.UTC)
	c := &retentionClock{now: at}
	m := New(c)
	old := snapshot.Snapshot{Format: snapshot.FormatVersion, BuiltAt: at, Users: []contract.UserRecord{{ID: "one", TokenSHA256: "known"}}}
	changed := snapshot.Snapshot{Format: snapshot.FormatVersion, BuiltAt: at.Add(time.Second)}
	if err := m.applyConfirmed("old", old, nil, at); err != nil {
		t.Fatal(err)
	}
	c.now = at.Add(time.Minute)
	if err := m.applyConfirmed("revoked", changed, nil, c.now); err != nil {
		t.Fatal(err)
	}
	for _, stamp := range []time.Time{at, c.now} {
		if err := m.applyConfirmed("old", old, nil, stamp); !errors.Is(err, ErrSnapshotSuperseded) {
			t.Fatal("accepted conflicting older build", err)
		}
	}
	if _, ok := m.Lookup("known"); ok || m.Fingerprint() != "revoked" {
		t.Fatal("stale response restored prior grant")
	}
}

type proofTransport func(*http.Request) (*http.Response, error)

func (send proofTransport) RoundTrip(r *http.Request) (*http.Response, error) { return send(r) }

func TestClockCorrectionAcceptsFreshRevocation(t *testing.T) {
	for _, delay := range []time.Duration{time.Minute, retention + time.Minute} {
		t.Run(delay.String(), func(t *testing.T) {
			at := time.Date(2026, 12, 4, 0, 0, 0, 0, time.UTC)
			clock := &retentionClock{now: at}
			sourceClock := &retentionClock{now: at.Add(2 * retention)}
			rows := []contract.UserRecord{{ID: "one", TokenSHA256: "known"}}
			var sourceErr error
			pub := snapshot.NewPublisher(func(context.Context) (snapshot.Snapshot, error) {
				return snapshot.Snapshot{Users: rows}, sourceErr
			}, sourceClock)
			ctx := context.Background()
			if _, err := pub.Rebuild(ctx); err != nil {
				t.Fatal(err)
			}
			m := New(clock)
			handler := snapshot.Handler(pub, time.Millisecond)
			var response, replay *httptest.ResponseRecorder
			var legacy bool
			client := &http.Client{Transport: proofTransport(func(r *http.Request) (*http.Response, error) {
				if replay != nil {
					result := *replay.Result()
					result.Body = io.NopCloser(bytes.NewReader(replay.Body.Bytes()))
					result.Header = result.Header.Clone()
					if legacy {
						result.Header.Del(snapshot.ReadProofHeader)
					}
					return &result, nil
				}
				response = httptest.NewRecorder()
				handler.ServeHTTP(response, r)
				return response.Result(), nil
			})}
			puller := NewPuller(client, "https://snapshot.test", m, slog.Default())
			if err := puller.Once(ctx); err != nil || response.Code != 200 {
				t.Fatalf("first future build: %v", err)
			}
			first := response
			sourceClock.now = sourceClock.now.Add(time.Hour)
			clock.now = at.Add(time.Second)
			if err := puller.Once(ctx); err != nil || response.Code != 304 || response.Header().Get(snapshot.FormatHeader) != "1" {
				t.Fatalf("second future proof: %v", err)
			}
			second := response
			_, priorGeneration, _ := m.pollBase()
			clock.now = at.Add(delay)
			m.State()
			// After the correction the publisher still leads the subscriber by 1ms.
			sourceClock.now = clock.now.Add(time.Millisecond)
			rows = nil
			if err := puller.Once(ctx); err != nil || response.Code != 200 {
				t.Fatalf("fresh revocation after correction: %v", err)
			}
			if _, ok := m.Lookup("known"); ok {
				t.Fatal("revoked grant retained")
			}
			// The subscriber eventually reaches the old remote stamp. Neither an
			// old receipt nor stripping the receipt can restore the old account.
			clock.now = at.Add(2 * retention)
			m.State()
			current := m.Fingerprint()
			for _, cached := range []*httptest.ResponseRecorder{first, second} {
				replay = cached
				for _, legacy = range []bool{false, true} {
					if err := puller.Once(ctx); err == nil || m.Fingerprint() != current {
						t.Fatal("old response replaced the current state", err)
					}
				}
			}
			clock.now = clock.now.Add(time.Hour)
			m.State()
			if err := m.install("old", snapshot.Snapshot{}, snapshot.ErrUnknownFormat, clock.now, publisherTime, &priorGeneration); !errors.Is(err, ErrSnapshotSuperseded) || m.State().Alarm != ErrSnapshotExpired.Error() {
				t.Fatal("late unknown format changed the active alarm", err)
			}
			replay = nil
			sourceErr = errors.New("database offline")
			if err := puller.Once(ctx); err == nil || response.Code != 503 || response.Header().Get(snapshot.ReadProofHeader) != "" {
				t.Fatal("cached build was attested after a failed database read", err)
			}
			sourceErr = nil
			if err := puller.Once(ctx); err != nil || m.Fingerprint() == "" {
				t.Fatal("current empty snapshot did not recover", err)
			}
		})
	}
}

func TestFutureTimestampFromLegacyPublisherRequiresFreshProof(t *testing.T) {
	at := time.Date(2026, 12, 4, 0, 0, 0, 0, time.UTC)
	clock := &retentionClock{now: at}
	m := New(clock)
	s := snapshot.Snapshot{Users: []contract.UserRecord{{ID: "one", TokenSHA256: "known"}}}
	if err := m.applyConfirmed("grant", s, nil, at); err != nil {
		t.Fatal(err)
	}
	future := at.Add(retention * 2)
	m.confirm("grant", future)
	if m.Fingerprint() != "" || m.State().Alarm != ErrReadProofRequired.Error() {
		t.Fatal("ambiguous legacy confirmation retained grants")
	}
	clock.now = future
	if err := m.applyConfirmed("grant", s, nil, future); !errors.Is(err, ErrReadProofRequired) {
		t.Fatal("legacy replay became valid as time passed", err)
	}
}

func TestLateUnknownFormatDoesNotRaiseAnAlarm(t *testing.T) {
	at := time.Date(2026, 12, 4, 0, 0, 0, 0, time.UTC)
	m := New(&retentionClock{now: at})
	started := make(chan struct{})
	release := make(chan struct{})
	client := &http.Client{Transport: proofTransport(func(r *http.Request) (*http.Response, error) {
		close(started)
		<-release
		w := httptest.NewRecorder()
		w.Header().Set(snapshot.FormatHeader, "3")
		w.Header().Set(snapshot.ReadProofHeader, r.Header.Get(snapshot.ReadProofHeader))
		w.WriteHeader(http.StatusOK)
		return w.Result(), nil
	})}
	puller := NewPuller(client, "https://snapshot.test", m, slog.Default())
	result := make(chan error, 1)
	go func() { result <- puller.Once(context.Background()) }()
	<-started
	err := m.Apply("current", snapshot.Snapshot{}, nil)
	close(release)
	if err != nil {
		t.Fatal(err)
	}
	if err := <-result; !errors.Is(err, ErrSnapshotSuperseded) || m.State().Alarm != "" {
		t.Fatal("late HTTP response set a false format alarm", err)
	}
}

func TestSnapshotHTTPDigestMustMatchTheWire(t *testing.T) {
	s := snapshot.Snapshot{Format: snapshot.FormatVersion, BuiltAt: time.Now()}
	b, err := snapshot.Encode(s)
	if err != nil {
		t.Fatal(err)
	}
	digest, err := snapshot.Fingerprint(s)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = snapshot.DecodeTagged(bytes.NewReader(b), digest); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"", fmt.Sprintf("%064x", 1)} {
		if _, err = snapshot.DecodeTagged(bytes.NewReader(b), bad); !errors.Is(err, snapshot.ErrBroken) {
			t.Fatalf("accepted an unbound ETag %q", bad)
		}
	}
}
