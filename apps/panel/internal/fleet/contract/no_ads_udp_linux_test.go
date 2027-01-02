//go:build linux

package contract

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"strconv"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/google/uuid"
)

// Only used in isolated network namespaces. The unrestricted
// control terminates the same VLESS UDP framing on a separate test inbound.
type profileDatagrams struct {
	retained, closed int
	quic             bool
	ids              map[string]string
	reference        uuid.UUID
	sawDNS           func(string) bool
	mu               sync.Mutex
	seen             map[string][]string
	peers            map[string]string
	expected         map[string]string
}

func newProfileDatagrams(t *testing.T, ids map[string]string, dns func(string) bool, quic bool) *profileDatagrams {
	d := &profileDatagrams{quic: quic, ids: ids, reference: uuid.New(), sawDNS: dns, seen: map[string][]string{}, peers: map[string]string{}, expected: map[string]string{}}
	// Stop all receivers and drain their goroutines before the final ledger check.
	t.Cleanup(func() {
		d.mu.Lock()
		defer d.mu.Unlock()
		if len(d.expected) == 0 {
			t.Error("missing UDP phases")
		}
		for key, want := range d.expected {
			if want == "" && d.sawDNS(key+".blocked.google.test") {
				t.Error("late DNS on denied UDP route")
			}
			got := d.seen[key]
			if want == "" && len(got) != 0 || want != "" && (len(got) != 1 || got[0] != want) {
				t.Error("unexpected late, duplicate or missing datagram")
			}
		}
		for key := range d.seen {
			if _, ok := d.expected[key]; !ok {
				t.Error("unexpected datagram")
			}
		}
	})
	ports := []int{19443, 19441, 19442, 19445}
	if quic {
		ports = append(ports, 443)
	}
	for _, p := range ports {
		pc, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: p})
		if err != nil {
			t.Fatal("UDP witness unavailable")
		}
		done := make(chan struct{})
		t.Cleanup(func() { _ = pc.Close(); <-done })
		go func() {
			defer close(done)
			var b [2048]byte
			for {
				n, src, err := pc.ReadFromUDP(b[:])
				if err != nil {
					if !errors.Is(err, net.ErrClosed) {
						t.Error("UDP witness read")
					}
					return
				}
				if !src.IP.Equal(net.IPv4(127, 0, 0, 1)) || src.Port == 0 {
					t.Error("unexpected UDP sender")
					return
				}
				key := string(b[:n])
				marker := strconv.Itoa(p)
				d.mu.Lock()
				d.peers[key] = src.String()
				d.seen[key] = append(d.seen[key], marker)
				d.mu.Unlock()
				if _, err := pc.WriteToUDP([]byte(marker+key), src); err != nil && !errors.Is(err, net.ErrClosed) {
					t.Error("UDP witness write")
				}
			}
		}()
	}
	return d
}

// Each mock exit has its own UDP receiver. Unlike TCP, the SOCKS datagram
// alone carries no account, so these markers prove direction only.
func (d *profileDatagrams) routes(in, out, rules []map[string]any) ([]map[string]any, []map[string]any, []map[string]any) {
	type obj = map[string]any
	in = append(in, obj{"listen": "127.0.0.1", "port": 12580, "tag": "udp-control", "protocol": "vless", "settings": obj{"clients": []obj{{"id": d.reference.String()}}, "decryption": "none"}})
	out = append(out, obj{"tag": "control-direct", "protocol": "freedom"})
	rules = append(rules, obj{"type": "field", "inboundTag": []string{"udp-control"}, "outboundTag": "control-direct"})
	for _, dir := range []string{"1", "2"} {
		tag := "udp-" + dir
		out = append(out, obj{"protocol": "freedom", "tag": tag, "settings": obj{"redirect": "127.0.0.1:1944" + dir}})
		rules = append(rules, obj{"type": "field", "network": "udp", "inboundTag": []string{dir}, "outboundTag": tag})
	}
	return in, out, rules
}

// Use a new VLESS request for every probe. Do not infer a fresh decision
// from a datagram travelling over a previously authenticated association.
func (d *profileDatagrams) probe(t *testing.T, tag string, port uint16, domain bool, want string) {
	t.Helper()
	dst := "127.0.0.1:12443"
	id := d.reference
	if tag == "control" {
		dst = "127.0.0.1:12580"
	} else {
		var err error
		id, err = uuid.Parse(d.ids[tag])
		if err != nil {
			t.Fatal("invalid RAW identity")
		}
	}
	c, err := net.DialTimeout("tcp4", dst, time.Second)
	if err != nil {
		t.Fatal("UDP entry unavailable")
	}
	defer c.Close()
	key := uuid.NewString()
	host := key + ".blocked.google.test"
	// VLESS v0, no addons, UDP, destination port and address.
	frame := append([]byte{0}, id[:]...)
	frame = append(frame, 0, 2, byte(port>>8), byte(port))
	if domain {
		frame = append(frame, 2, byte(len(host)))
		frame = append(frame, host...)
	} else {
		frame = append(frame, 1, 127, 0, 0, 1)
	}
	frame = binary.BigEndian.AppendUint16(frame, uint16(len(key)))
	frame = append(frame, key...)
	d.mu.Lock()
	d.expected[key] = want
	d.mu.Unlock()
	limit := 2 * time.Second
	if want == "" {
		limit = 350 * time.Millisecond
	}
	if c.SetDeadline(time.Now().Add(limit)) != nil {
		t.Fatal("UDP deadline")
	}
	if n, e := c.Write(frame); e != nil || n != len(frame) {
		t.Fatal("UDP VLESS send")
	}
	var header [4]byte
	n, e := io.ReadFull(c, header[:])
	if want == "" {
		if n != 0 || (!errors.Is(e, io.EOF) && !errors.Is(e, os.ErrDeadlineExceeded) && !errors.Is(e, syscall.ECONNRESET)) {
			t.Fatalf("unexpected UDP reply for %s port %d", tag, port)
		}
	} else {
		if e != nil || header[0] != 0 || header[1] != 0 || int(binary.BigEndian.Uint16(header[2:])) != len(want+key) {
			t.Fatalf("missing UDP frame for %s port %d domain %t", tag, port, domain)
		}
		reply := make([]byte, len(want+key))
		if _, err := io.ReadFull(c, reply); err != nil || string(reply) != want+key {
			t.Fatalf("wrong UDP path for %s port %d", tag, port)
		}
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	hits := d.seen[key]
	if want == "" && len(hits) != 0 || want != "" && (len(hits) != 1 || hits[0] != want) {
		t.Fatalf("unexpected UDP receiver for %s port %d", tag, port)
	}
	if domain && d.sawDNS(host) != (want != "") {
		t.Fatalf("unexpected UDP DNS for %s port %d", tag, port)
	}
}

func (d *profileDatagrams) phase(t *testing.T, phase string, hold func(string, string) *heldProfile) {
	t.Helper()
	switch phase {
	case "granted", "restricted", "revoked", "offline":
	default:
		return
	}
	d.mu.Lock()
	start := len(d.expected)
	d.mu.Unlock()
	d.probe(t, "control", 443, false, "443")
	d.probe(t, "B0001", 19443, true, "19443")
	d.probe(t, "B0001", 443, true, "")
	d.probe(t, "A0002", 19443, false, "19442")
	d.probe(t, "A0002", 443, false, "")
	allowed := ""
	if phase == "granted" || phase == "restricted" {
		allowed = "19442"
	}
	d.probe(t, "A1702", 19443, false, allowed)
	d.probe(t, "A1702", 443, false, "")
	d.probe(t, "A1702", 19443, true, "")
	d.probe(t, "A1702", 443, true, "")
	first := ""
	if phase == "granted" {
		first = "19441"
	}
	d.probe(t, "A1701", 19443, false, first)
	d.probe(t, "A1701", 443, false, "")
	d.probe(t, "A0001", 19443, false, first)
	d.probe(t, "A0001", 443, false, "")
	d.probe(t, "B0001", 443, false, "")
	d.probe(t, "B0001", 19443, false, "19441")
	// TCP to the same IP and port must continue to work. Use the
	// existing RAW-based Xray clients and validate the receiving socket.
	for _, tag := range []string{"B0001", "A0002", "A1702"} {
		if tag == "A1702" && allowed == "" {
			continue
		}
		tcp := hold(tag, "tcp443")
		tcp.check(t, false)
		_ = tcp.conn.Close()
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if len(d.expected)-start != 15 {
		t.Fatal("incomplete UDP probe matrix")
	}
	fmt.Println("UDP_CHECKED", phase)
}
