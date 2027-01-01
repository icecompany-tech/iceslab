//go:build linux

package xray

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strconv"
	"syscall"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/icecompany-tech/iceslab/apps/node/internal/dto"
)

// Keep the actual TCP connection, with no client capable of retrying or
// re-dialling it. Each round asks the HTTP observer to attest its own tuple.
type noAdsHTTPStream struct {
	conn                     net.Conn
	reader                   *bufio.Reader
	host, source, dest, peer string
}

func holdNoAdsStream(t *testing.T, u xrayClient, proxy, target, source, dest string) *noAdsHTTPStream {
	t.Helper()
	_, ps, err := net.SplitHostPort(proxy)
	if err != nil {
		t.Fatal("invalid client address")
	}
	port, err := strconv.Atoi(ps)
	if err != nil {
		t.Fatal("invalid client port")
	}
	conn, err := socksDial(port, u.Login, u.ID, "127.0.0.44:"+target)
	if err != nil {
		t.Fatal("held stream SOCKS connection")
	}
	t.Cleanup(func() { _ = conn.Close() })
	stream := &noAdsHTTPStream{conn: conn, reader: bufio.NewReader(conn), host: uuid.NewString() + ".google.test:" + target, source: source, dest: dest}
	stream.roundTrip(t, "before")
	return stream
}

func (s *noAdsHTTPStream) roundTrip(t *testing.T, phase string) {
	t.Helper()
	marker := "/" + uuid.NewString()
	if s.conn.SetDeadline(time.Now().Add(4*time.Second)) != nil {
		t.Fatal("stream deadline")
	}
	if _, err := fmt.Fprintf(s.conn, "GET %s HTTP/1.1\r\nHost: %s\r\nX-Held: yes\r\n\r\n", marker, s.host); err != nil {
		t.Fatalf("%s stream write", phase)
	}
	resp, err := http.ReadResponse(s.reader, nil)
	if err != nil {
		t.Fatalf("%s stream response", phase)
	}
	body, readErr := io.ReadAll(io.LimitReader(resp.Body, 64))
	_ = resp.Body.Close()
	peer := resp.Header.Get("X-Observed-Peer")
	from, _, e := net.SplitHostPort(peer)
	if e != nil || from != s.source || resp.Header.Get("X-Observed-Destination") != s.dest || resp.Header.Get("X-Observed-Host") != s.host ||
		(s.peer != "" && s.peer != peer) || resp.Close || resp.StatusCode != 200 || readErr != nil || string(body) != marker {
		t.Fatalf("%s stream marker or connection changed", phase)
	}
	s.peer = peer
}

func (s *noAdsHTTPStream) requireClosed(t *testing.T) {
	t.Helper()
	if s.conn.SetReadDeadline(time.Now().Add(4*time.Second)) != nil {
		t.Fatal("close deadline")
	}
	if _, err := s.reader.ReadByte(); !errors.Is(err, io.EOF) && !errors.Is(err, syscall.ECONNRESET) {
		t.Fatal("held stream closure unconfirmed")
	}
}

func noAdsSessions(t *testing.T, ctx context.Context, a *Adapter, want map[string]dto.LiveAddress) dto.LiveSessions {
	t.Helper()
	for end := time.Now().Add(5 * time.Second); ; time.Sleep(100 * time.Millisecond) {
		snapshot, err := a.LiveSessions(ctx)
		if err != nil || !snapshot.Complete || snapshot.Ticket == "" {
			t.Fatal("incomplete session observation")
		}
		seen := map[string]bool{}
		for _, row := range snapshot.Rows {
			expected, ok := want[row.Email]
			if ok && row.Address == expected.Address && row.Removed == expected.Removed && row.LastSeen > 0 {
				seen[row.Email] = true
			}
		}
		if len(seen) == len(want) && len(snapshot.Rows) == len(want) {
			return snapshot
		}
		if time.Now().After(end) {
			t.Fatalf("session identity or removal mismatch rows %d matched %d", len(snapshot.Rows), len(seen))
		}
	}
}
