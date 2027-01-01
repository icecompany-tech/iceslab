//go:build linux

package server

import (
	"bytes"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
	"net"
	"sort"
	"strconv"
	"sync"
	"testing"
	"time"
)

const (
	t28UDPSamples = 100
	t28UDPPayload = 256
)

type t28UDPSummary struct {
	rtts       []int64
	received   int
	lost       int
	duplicates int
}

type t28UDPOrigin struct {
	mu    sync.Mutex
	ports map[[24]byte]int
	seen  map[[24]byte]int
	hits  int
}

func (o *t28UDPOrigin) record(payload []byte, port int) {
	o.mu.Lock()
	o.hits++
	if len(payload) < 24 {
		o.mu.Unlock()
		return
	}
	var key [24]byte
	copy(key[:], payload[:24])
	o.ports[key] = port
	o.seen[key]++
	o.mu.Unlock()
}

func (o *t28UDPOrigin) sender(payload []byte) (int, int) {
	var key [24]byte
	copy(key[:], payload[:24])
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.ports[key], o.seen[key]
}

func (o *t28UDPOrigin) total() int {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.hits
}

func t28MeasureUDP(t *testing.T, via func(origin string) string) func() {
	if via == nil {
		t.Fatal("missing Xray UDP adapter")
	}
	deadline := time.Now().Add(150 * time.Second)
	originConn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.ParseIP("127.0.0.1"), Port: 0})
	if err != nil {
		t.Fatal("UDP origin: ", err)
	}
	originAddr := "127.0.0.1:" + strconv.Itoa(originConn.LocalAddr().(*net.UDPAddr).Port)
	origin := &t28UDPOrigin{ports: map[[24]byte]int{}, seen: map[[24]byte]int{}}

	stop := make(chan struct{})
	serveDone := make(chan struct{})
	serveErr := make(chan error, 1)
	var serveOnce sync.Once
	go func() {
		defer close(serveDone)
		var packet [64 * 1024]byte
		for {
			if err := originConn.SetReadDeadline(time.Now().Add(250 * time.Millisecond)); err != nil {
				serveOnce.Do(func() { serveErr <- err })
				return
			}
			n, peer, err := originConn.ReadFromUDP(packet[:])
			if err != nil {
				if ne, ok := err.(net.Error); ok && ne.Timeout() {
					select {
					case <-stop:
						return
					default:
						continue
					}
				}
				select {
				case <-stop:
					return
				default:
					serveOnce.Do(func() { serveErr <- err })
					return
				}
			}
			if peer.IP.String() != "127.0.0.1" {
				serveOnce.Do(func() { serveErr <- errors.New("non-loopback UDP peer") })
				return
			}
			origin.record(packet[:n], peer.Port)
			if _, err := originConn.WriteToUDP(packet[:n], peer); err != nil {
				select {
				case <-stop:
					return
				default:
					serveOnce.Do(func() { serveErr <- err })
					return
				}
			}
		}
	}()
	t.Cleanup(func() {
		close(stop)
		if err := originConn.Close(); err != nil {
			t.Error("UDP origin close: ", err)
		}
		<-serveDone
		select {
		case err := <-serveErr:
			t.Error("UDP origin: ", err)
		default:
		}
	})
	var revoked bool
	expectedCleanupHits := 0
	t.Cleanup(func() {
		if !revoked {
			return
		}
		until := time.Now().Add(500 * time.Millisecond)
		for {
			if origin.total() != expectedCleanupHits {
				t.Error("late UDP packet reached revoked origin")
				return
			}
			if time.Now().After(until) {
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
	})

	viaAddr := via(originAddr)
	t28RequireLoopbackEndpoint(t, viaAddr, originAddr)
	direct := t28RunUDPPath(t, "direct", originAddr, origin, deadline)
	xray := t28RunUDPPath(t, "xray", viaAddr, origin, deadline)
	t28PrintUDPSummary("direct", direct)
	t28PrintUDPSummary("xray", xray)

	return func() {
		if revoked {
			t.Fatal("T28 UDP revoke probe repeated")
		}
		revoked = true
		freshNonce := func() [16]byte {
			var nonce [16]byte
			if _, err := rand.Read(nonce[:]); err != nil {
				t.Fatal("UDP revoke nonce: ", err)
			}
			return nonce
		}
		makePayload := func(nonce [16]byte) []byte {
			return t28UDPPayloadBytes(nonce, 0)
		}
		directEcho := func() {
			directConn, err := net.DialUDP("udp4", nil, mustT28UDPAddr(t, originAddr))
			if err != nil {
				t.Fatal("UDP direct revoke dial: ", err)
			}
			directPayload := makePayload(freshNonce())
			t28UDPExchange(t, directConn, directPayload, 2*time.Second)
			directPort := directConn.LocalAddr().(*net.UDPAddr).Port
			if err := directConn.Close(); err != nil {
				t.Error("UDP direct revoke close: ", err)
			}
			peerPort, count := origin.sender(directPayload)
			if count != 1 || peerPort != directPort {
				t.Fatal("direct UDP revoke control mismatch")
			}
		}
		before := origin.total()
		// Direct remains a positive one-packet control on both sides of the denial.
		directEcho()

		// The same Xray endpoint must now be silent for a fresh client socket.
		viaConn, err := net.DialUDP("udp4", nil, mustT28UDPAddr(t, viaAddr))
		if err != nil {
			t.Fatal("UDP revoked dial: ", err)
		}
		viaPayload := makePayload(freshNonce())
		if err := viaConn.SetDeadline(time.Now().Add(2 * time.Second)); err != nil {
			_ = viaConn.Close()
			t.Fatal("UDP revoked deadline: ", err)
		}
		if n, err := viaConn.Write(viaPayload); err != nil || n != len(viaPayload) {
			_ = viaConn.Close()
			t.Fatal("UDP revoked send: ", err)
		}
		var response [t28UDPPayload + 1]byte
		n, err := viaConn.Read(response[:])
		if closeErr := viaConn.Close(); closeErr != nil {
			t.Error("UDP revoked close: ", closeErr)
		}
		if n != 0 || err == nil {
			t.Fatal("revoked UDP path answered")
		}
		if ne, ok := err.(net.Error); !ok || !ne.Timeout() {
			t.Fatal("revoked UDP path did not timeout")
		}
		if origin.total() != before+1 {
			t.Fatal("revoked UDP packet reached origin")
		}
		directEcho()
		expectedCleanupHits = before + 2
		if origin.total() != expectedCleanupHits {
			t.Fatal("post-revoke direct UDP control mismatch")
		}
	}
}

func t28RequireLoopbackEndpoint(t *testing.T, endpoint, origin string) {
	host, port, err := net.SplitHostPort(endpoint)
	if err != nil || host != "127.0.0.1" {
		t.Fatalf("invalid Xray UDP endpoint")
	}
	n, err := strconv.Atoi(port)
	if err != nil || n < 1 || n > 65535 || endpoint == origin {
		t.Fatalf("invalid Xray UDP endpoint")
	}
}

func mustT28UDPAddr(t *testing.T, endpoint string) *net.UDPAddr {
	remote, err := net.ResolveUDPAddr("udp4", endpoint)
	if err != nil {
		t.Fatal("UDP endpoint: ", err)
	}
	return remote
}

func t28UDPPayloadBytes(nonce [16]byte, sequence uint64) []byte {
	payload := make([]byte, t28UDPPayload)
	copy(payload, nonce[:])
	binary.BigEndian.PutUint64(payload[16:24], sequence)
	for i := 24; i < len(payload); i++ {
		payload[i] = byte(i) ^ byte(sequence)
	}
	return payload
}

func t28UDPExchange(t *testing.T, conn *net.UDPConn, payload []byte, wait time.Duration) int64 {
	started := time.Now()
	if err := conn.SetDeadline(time.Now().Add(wait)); err != nil {
		t.Fatal("UDP deadline: ", err)
	}
	if n, err := conn.Write(payload); err != nil || n != len(payload) {
		t.Fatal("UDP send: ", err)
	}
	got := make([]byte, len(payload)+1)
	n, err := conn.Read(got)
	elapsed := time.Since(started).Microseconds()
	if err != nil || n != len(payload) {
		t.Fatal("UDP echo: ", err)
	}
	got = got[:n]
	if !bytes.Equal(got, payload) {
		t.Fatal("UDP echo body mismatch")
	}
	return elapsed
}

func t28RunUDPPath(t *testing.T, path, endpoint string, origin *t28UDPOrigin, deadline time.Time) t28UDPSummary {
	remote := mustT28UDPAddr(t, endpoint)
	conn, err := net.DialUDP("udp4", nil, remote)
	if err != nil {
		t.Fatal("UDP dial: ", err)
	}
	defer func() {
		if err := conn.Close(); err != nil {
			t.Error("UDP client close: ", err)
		}
	}()

	var nonce [16]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		t.Fatal("UDP nonce: ", err)
	}
	sequence := uint64(0)
	roundTrip := func(seq uint64, wait time.Duration) int64 {
		payload := t28UDPPayloadBytes(nonce, seq)
		elapsed := t28UDPExchange(t, conn, payload, wait)
		peerPort, count := origin.sender(payload)
		clientPort := conn.LocalAddr().(*net.UDPAddr).Port
		if count != 1 || (path == "direct" && peerPort != clientPort) || (path == "xray" && peerPort == clientPort) {
			t.Fatal("UDP sender port mismatch")
		}
		return elapsed
	}

	roundTrip(sequence, 5*time.Second)
	sequence++
	rtts := make([]int64, 0, t28UDPSamples)
	for i := 0; i < t28UDPSamples; i++ {
		if time.Now().After(deadline) {
			t.Fatal("T28 UDP measurement deadline")
		}
		rtts = append(rtts, roundTrip(sequence, 2*time.Second))
		sequence++
	}
	if err := conn.SetReadDeadline(time.Now().Add(20 * time.Millisecond)); err != nil {
		t.Fatal("UDP duplicate deadline: ", err)
	}
	var extra [t28UDPPayload + 1]byte
	if n, err := conn.Read(extra[:]); err == nil {
		if n > 0 {
			t.Fatal("UDP duplicate response")
		}
		t.Fatal("UDP empty response")
	} else {
		if n != 0 {
			t.Fatal("UDP drain returned data with error")
		}
		if ne, ok := err.(net.Error); !ok || !ne.Timeout() {
			t.Fatal("UDP drain: ", err)
		}
	}
	return t28UDPSummary{rtts: rtts, received: len(rtts)}
}

func t28PrintUDPSummary(path string, summary t28UDPSummary) {
	rtts := append([]int64(nil), summary.rtts...)
	sort.Slice(rtts, func(i, j int) bool { return rtts[i] < rtts[j] })
	p50 := rtts[(len(rtts)*50+99)/100-1]
	p95 := rtts[(len(rtts)*95+99)/100-1]
	var jitter int64
	for i := 1; i < len(summary.rtts); i++ {
		delta := summary.rtts[i] - summary.rtts[i-1]
		if delta < 0 {
			delta = -delta
		}
		jitter += delta
	}
	if len(summary.rtts) > 1 {
		jitter /= int64(len(summary.rtts) - 1)
	}
	fmt.Printf("T28 UDP path=%s sent=%d received=%d p50_us=%d p95_us=%d jitter_us=%d lost=%d duplicates=%d\n",
		path, t28UDPSamples, summary.received, p50, p95, jitter, summary.lost, summary.duplicates)
}
