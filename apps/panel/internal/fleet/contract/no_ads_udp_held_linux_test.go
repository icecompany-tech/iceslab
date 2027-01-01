//go:build linux

package contract

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"syscall"
	"testing"
	"time"

	"github.com/google/uuid"
)

// A VLESS UDP association starts with one credential and destination. All
// subsequent packets are length-prefixed on that SAME connection. No
// reconnect or fallback is allowed, even across a long River retry.
type heldAssociation struct {
	d                       *profileDatagrams
	conn                    net.Conn
	tag, marker, peer, host string
}

func (d *profileDatagrams) openAssociation(t *testing.T, tag, marker string) *heldAssociation {
	t.Helper()
	return d.openDestination(t, tag, marker, "")
}

func (d *profileDatagrams) openDestination(t *testing.T, tag, marker, host string) *heldAssociation {
	t.Helper()
	c, e := net.DialTimeout("tcp4", "127.0.0.1:12443", time.Second)
	if e != nil {
		t.Fatal("UDP association unavailable")
	}
	t.Cleanup(func() { _ = c.Close() })
	h := &heldAssociation{d: d, conn: c, tag: tag, marker: marker, host: host}
	h.check(t, false)
	h.check(t, false)
	return h
}

func (h *heldAssociation) check(t *testing.T, closed bool) {
	t.Helper()
	key := uuid.NewString()
	var frame []byte
	if h.peer == "" {
		if closed {
			t.Fatal("untested UDP association")
		}
		id, e := uuid.Parse(h.d.ids[h.tag])
		if e != nil {
			t.Fatal("invalid RAW association")
		}
		port := uint16(19443)
		if h.marker == "19445" {
			port = 19445
		}
		frame = append([]byte{0}, id[:]...)
		frame = append(frame, 0, 2, byte(port>>8), byte(port))
		if h.host == "" {
			frame = append(frame, 1, 127, 0, 0, 1)
		} else {
			frame = append(frame, 2, byte(len(h.host)))
			frame = append(frame, h.host...)
		}
	}
	frame = binary.BigEndian.AppendUint16(frame, uint16(len(key)))
	frame = append(frame, key...)
	want := h.marker
	if closed {
		want = ""
	}
	h.d.mu.Lock()
	h.d.expected[key] = want
	h.d.mu.Unlock()
	if h.host != "" && h.d.sawDNS(h.host) {
		t.Fatal("named datagram resolved at entry")
	}
	if h.conn.SetDeadline(time.Now().Add(2*time.Second)) != nil {
		t.Fatal("association deadline")
	}
	n, sendErr := h.conn.Write(frame)
	if closed {
		var b [1]byte
		n, e := h.conn.Read(b[:])
		if n != 0 || (!errors.Is(e, io.EOF) && !errors.Is(e, syscall.ECONNRESET)) {
			t.Errorf("held UDP not closed tag=%s path=%s reply=%t", h.tag, h.marker, n > 0)
		}
	} else {
		if n != len(frame) || sendErr != nil {
			t.Fatalf("lost UDP sender %s path=%s", h.tag, h.marker)
		}
		var header [4]byte
		buf := header[2:]
		if h.peer == "" {
			buf = header[:]
		}
		if _, e := io.ReadFull(h.conn, buf); e != nil || header[0] != 0 || header[1] != 0 || int(binary.BigEndian.Uint16(header[2:])) != len(want+key) {
			h.d.mu.Lock()
			count := len(h.d.seen[key])
			h.d.mu.Unlock()
			t.Fatalf("UDP association response %s path=%s initial=%t timeout=%t eof=%t reset=%t receiver=%d", h.tag, h.marker, h.peer == "", errors.Is(e, os.ErrDeadlineExceeded), errors.Is(e, io.EOF), errors.Is(e, syscall.ECONNRESET), count)
		}
		packet := make([]byte, len(want+key))
		if _, e := io.ReadFull(h.conn, packet); e != nil || string(packet) != want+key {
			t.Fatalf("wrong UDP association %s path=%s", h.tag, h.marker)
		}
	}
	h.d.mu.Lock()
	defer h.d.mu.Unlock()
	hits := h.d.seen[key]
	if h.host != "" && h.d.sawDNS(h.host) {
		t.Fatal("named datagram used local DNS")
	}
	if closed {
		h.d.closed++
		if len(hits) != 0 {
			t.Errorf("revoked datagram delivered tag=%s path=%s", h.tag, h.marker)
		}
		return
	}
	peer := h.d.peers[key]
	if len(hits) != 1 || hits[0] != want || peer == "" || h.peer != "" && peer != h.peer {
		t.Fatalf("UDP witness changed %s path=%s", h.tag, h.marker)
	}
	h.peer = peer
	h.d.retained++
}

type heldUDPSet struct {
	first, firstPlain, second, direct, plain, neighbor *heldAssociation
	lastProbe                                          time.Time
}

func (h *heldUDPSet) maintain(t *testing.T, phase string) {
	if h.neighbor == nil || time.Since(h.lastProbe) < 4*time.Second {
		return
	}
	switch phase {
	case "pending-late", "restricted":
		h.neighbor.check(t, false)
	case "offline-again", "revoked":
		h.neighbor.check(t, false)
		h.plain.check(t, false)
	default:
		return
	}
	h.lastProbe = time.Now()
}

func (h *heldUDPSet) phase(t *testing.T, d *profileDatagrams, phase string, outage, stall bool) {
	t.Helper()
	// Count only explicit checkpoints, never the background liveness probes.
	d.retained, d.closed = 0, 0
	switch phase {
	case "granted":
		h.neighbor = d.openAssociation(t, "B0001", "19441")
		h.first = d.openAssociation(t, "A1701", "19441")
		h.firstPlain = d.openAssociation(t, "A0001", "19441")
		h.second = d.openAssociation(t, "A1702", "19442")
		h.direct = d.openAssociation(t, "A1702", "19445")
	case "pending", "pending-late":
		h.neighbor.check(t, false)
		if phase == "pending" {
			h.first.check(t, true)
			h.firstPlain.check(t, true)
			h.second.check(t, true)
			h.direct.check(t, true)
		}
		second, shortcut, plain := "", "", ""
		if phase == "pending-late" && os.Getenv("ICESLAB_NO_ADS_RECOVERY") == "1" {
			second, shortcut, plain = "19442", "19445", "19442"
		}
		d.probe(t, "A1701", 19443, false, "")
		d.probe(t, "A1702", 19443, false, second)
		d.probe(t, "A1702", 19445, false, shortcut)
		d.probe(t, "A0002", 19443, false, plain)
	case "restricted":
		h.neighbor.check(t, false)
		if outage {
			h.first.check(t, true)
			h.firstPlain.check(t, true)
			h.second.check(t, false)
			h.direct.check(t, false)
		} else {
			h.second = d.openAssociation(t, "A1702", "19442")
			h.direct = d.openAssociation(t, "A1702", "19445")
		}
		h.plain = d.openAssociation(t, "A0002", "19442")
	case "offline", "offline-again", "revoked":
		end := phase == "offline" || phase == "revoked" && !outage
		h.neighbor.check(t, end && stall)
		h.plain.check(t, end && stall)
		if end {
			h.second.check(t, true)
			h.direct.check(t, true)
			if stall {
				h.neighbor = d.openAssociation(t, "B0001", "19441")
				h.plain = d.openAssociation(t, "A0002", "19442")
			}
		}
		d.probe(t, "A1702", 19445, false, "")
		if phase == "offline-again" {
			d.probe(t, "A1702", 19443, false, "")
		}
	default:
		return
	}
	h.lastProbe = time.Now()
	fmt.Println("HELD_UDP_CHECKED", phase, d.retained, d.closed)
}
