//go:build linux

package contract

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"syscall"
	"testing"
	"time"

	"github.com/google/uuid"
)

type heldProfileKey struct{}
type heldProfile struct {
	conn                   net.Conn
	reader                 *bufio.Reader
	host, marker, id, peer string
	forbid                 func(string)
}

func holdProfile(t *testing.T, proxy, port, marker string) *heldProfile {
	t.Helper()
	c, err := net.DialTimeout("tcp4", proxy, 2*time.Second)
	if err != nil {
		t.Fatal("missing HTTP proxy")
	}
	t.Cleanup(func() { _ = c.Close() })
	host := uuid.NewString() + ".google.test"
	if marker == "direct" {
		host = "127.0.0.1"
	}
	h := &heldProfile{conn: c, reader: bufio.NewReader(c), host: net.JoinHostPort(host, port), marker: marker}
	if c.SetDeadline(time.Now().Add(3*time.Second)) != nil {
		t.Fatal("CONNECT deadline")
	}
	if _, err := fmt.Fprintf(c, "CONNECT %s HTTP/1.1\r\nHost: %s\r\n\r\n", h.host, h.host); err != nil {
		t.Fatal("CONNECT failed")
	}
	resp, err := http.ReadResponse(h.reader, &http.Request{Method: http.MethodConnect})
	if err != nil || resp.StatusCode != 200 {
		t.Fatal("no CONNECT tunnel")
	}
	h.check(t, false)
	return h
}

// No client library or retry: both the raw CONNECT socket and the
// independent receiver's connection identity must survive a round trip.
func (h *heldProfile) check(t *testing.T, closed bool) {
	t.Helper()
	nonce := "/" + uuid.NewString()
	if closed {
		h.forbid(nonce)
	}
	if h.conn.SetDeadline(time.Now().Add(3*time.Second)) != nil {
		t.Fatal("held deadline")
	}
	_, send := fmt.Fprintf(h.conn, "GET %s HTTP/1.1\r\nHost: %s\r\n\r\n", nonce, h.host)
	if closed {
		_, e := h.reader.Peek(1)
		if errors.Is(e, io.EOF) || errors.Is(e, syscall.ECONNRESET) {
			return
		}
		if e != nil {
			t.Fatal("inconclusive held profile close")
		}
	}
	resp, err := http.ReadResponse(h.reader, nil)
	if send != nil || err != nil {
		t.Fatalf("held profile interrupted %s", h.marker)
	}
	body, e := io.ReadAll(io.LimitReader(resp.Body, 120))
	_ = resp.Body.Close()
	id, peer := resp.Header.Get("X-Receiver-ID"), resp.Header.Get("X-Receiver-Peer")
	if resp.StatusCode != 200 || resp.Close || e != nil || string(body) != h.marker+nonce || id == "" || peer == "" || resp.Header.Get("X-Receiver-Host") != h.host || h.id != "" && (id != h.id || peer != h.peer) {
		t.Fatal("held route or receiver changed")
	}
	h.id, h.peer = id, peer
	if closed {
		t.Errorf("old stream still reached %s after withdrawal", h.marker)
	}
}
