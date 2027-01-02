//go:build linux

package xray

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/icecompany-tech/iceslab/apps/node/internal/core"
	"github.com/icecompany-tech/iceslab/apps/node/internal/dto"
)

type sharedUDPAssociation struct {
	control net.Conn
	data    *net.UDPConn
}

func openSharedUDPAssociation(t *testing.T, socksPort int) *sharedUDPAssociation {
	t.Helper()
	control, err := net.DialTimeout("tcp4", fmt.Sprintf("127.0.0.1:%d", socksPort), 3*time.Second)
	if err != nil {
		t.Fatal("open UDP association control")
	}
	association := &sharedUDPAssociation{control: control}
	t.Cleanup(func() {
		if association.data != nil {
			_ = association.data.Close()
		}
		_ = association.control.Close()
	})
	if err := control.SetDeadline(time.Now().Add(3 * time.Second)); err != nil {
		t.Fatal("set UDP association control deadline")
	}
	if _, err := control.Write([]byte{5, 1, 0}); err != nil {
		t.Fatal("send SOCKS greeting")
	}
	var greeting [2]byte
	if _, err := io.ReadFull(control, greeting[:]); err != nil || greeting != [2]byte{5, 0} {
		t.Fatal("SOCKS rejected no-auth greeting")
	}
	if _, err := control.Write([]byte{5, 3, 0, 1, 0, 0, 0, 0, 0, 0}); err != nil {
		t.Fatal("send UDP ASSOCIATE")
	}
	var header [4]byte
	if _, err := io.ReadFull(control, header[:]); err != nil || header[0] != 5 || header[1] != 0 || header[2] != 0 {
		t.Fatal("SOCKS rejected UDP ASSOCIATE")
	}
	var relay net.IP
	switch header[3] {
	case 1:
		address := make([]byte, 4+2)
		if _, err := io.ReadFull(control, address); err != nil {
			t.Fatal("read IPv4 UDP relay")
		}
		relay = net.IP(address[:4])
		port := int(binary.BigEndian.Uint16(address[4:]))
		association.data = sharedDialUDPRelay(t, port)
	case 3:
		var length [1]byte
		if _, err := io.ReadFull(control, length[:]); err != nil {
			t.Fatal("read domain UDP relay length")
		}
		address := make([]byte, int(length[0])+2)
		if _, err := io.ReadFull(control, address); err != nil {
			t.Fatal("read domain UDP relay")
		}
		port := int(binary.BigEndian.Uint16(address[len(address)-2:]))
		relayName := string(address[:len(address)-2])
		relay = net.ParseIP(relayName)
		if relay == nil && strings.EqualFold(relayName, "localhost") {
			relay = net.IPv4(127, 0, 0, 1)
		}
		association.data = sharedDialUDPRelay(t, port)
	case 4:
		address := make([]byte, 16+2)
		if _, err := io.ReadFull(control, address); err != nil {
			t.Fatal("read IPv6 UDP relay")
		}
		port := int(binary.BigEndian.Uint16(address[16:]))
		relay = net.IP(address[:16])
		association.data = sharedDialUDPRelay(t, port)
	default:
		t.Fatal("SOCKS returned an unknown UDP relay address type")
	}
	if !sharedUDPRelayIsLoopback(relay) || association.data == nil {
		t.Fatal("SOCKS returned an invalid UDP relay")
	}
	return association
}

func sharedUDPRelayIsLoopback(ip net.IP) bool {
	return ip != nil && (ip.IsLoopback() || ip.IsUnspecified())
}

func sharedDialUDPRelay(t *testing.T, port int) *net.UDPConn {
	t.Helper()
	data, err := net.DialUDP("udp4", nil, &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: port})
	if err != nil {
		t.Fatal("open UDP relay")
	}
	return data
}

func (a *sharedUDPAssociation) exchange(marker string, target *net.UDPAddr) (bool, error) {
	if err := a.data.SetDeadline(time.Now().Add(3 * time.Second)); err != nil {
		return false, err
	}
	address := target.IP.To4()
	if address == nil {
		return false, errors.New("UDP target is not IPv4")
	}
	packet := make([]byte, 0, 10+len(marker))
	packet = append(packet, 0, 0, 0, 1)
	packet = append(packet, address...)
	var port [2]byte
	binary.BigEndian.PutUint16(port[:], uint16(target.Port))
	packet = append(packet, port[:]...)
	packet = append(packet, marker...)
	if n, err := a.data.Write(packet); err != nil || n != len(packet) {
		if err != nil {
			return false, err
		}
		return false, io.ErrShortWrite
	}
	response := make([]byte, 64*1024)
	n, err := a.data.Read(response)
	if err != nil {
		return false, err
	}
	if n < 10 || response[0] != 0 || response[1] != 0 || response[2] != 0 || response[3] != 1 ||
		!bytes.Equal(response[4:8], address) || binary.BigEndian.Uint16(response[8:10]) != uint16(target.Port) {
		return false, errors.New("invalid SOCKS UDP response target")
	}
	if !bytes.Equal(response[10:n], []byte(marker)) {
		return false, errors.New("UDP marker changed")
	}
	return true, nil
}

type sharedUDPEcho struct {
	conn    *net.UDPConn
	mu      sync.Mutex
	hits    map[string]int
	sources map[string]string
	peers   map[string]string
	done    chan error
}

func newSharedUDPEcho(t *testing.T) *sharedUDPEcho {
	t.Helper()
	conn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal("listen UDP echo")
	}
	echo := &sharedUDPEcho{conn: conn, hits: make(map[string]int), sources: make(map[string]string), peers: make(map[string]string), done: make(chan error, 1)}
	go func() {
		var packet [2048]byte
		for {
			n, peer, err := conn.ReadFromUDP(packet[:])
			if err != nil {
				if errors.Is(err, net.ErrClosed) {
					echo.done <- nil
					return
				}
				echo.done <- err
				return
			}
			if peer.IP.String() != sharedSourcePoolIP || n == 0 {
				echo.done <- errors.New("UDP source or payload mismatch")
				return
			}
			marker := string(packet[:n])
			echo.mu.Lock()
			echo.hits[marker]++
			echo.sources[marker] = peer.IP.String()
			echo.peers[marker] = peer.String()
			echo.mu.Unlock()
			if _, err := conn.WriteToUDP(packet[:n], peer); err != nil {
				echo.done <- err
				return
			}
		}
	}()
	t.Cleanup(func() {
		_ = conn.Close()
		if err := <-echo.done; err != nil {
			t.Error("UDP echo failed")
		}
	})
	return echo
}

func (e *sharedUDPEcho) count(marker string) int {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.hits[marker]
}

func (e *sharedUDPEcho) source(marker string) string {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.sources[marker]
}

func (e *sharedUDPEcho) peer(marker string) string {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.peers[marker]
}

func sharedUDPWaitQuiet(t *testing.T, echo *sharedUDPEcho, marker string) {
	t.Helper()
	timer := time.NewTimer(1200 * time.Millisecond)
	ticker := time.NewTicker(20 * time.Millisecond)
	defer timer.Stop()
	defer ticker.Stop()
	for {
		if echo.count(marker) != 0 {
			t.Fatal("revoked UDP association reached the origin")
		}
		select {
		case <-timer.C:
			return
		case <-ticker.C:
		}
	}
}

func sharedUDPAllow(t *testing.T, association *sharedUDPAssociation, echo *sharedUDPEcho, target *net.UDPAddr, marker string) {
	t.Helper()
	got, err := association.exchange(marker, target)
	if err != nil || !got || echo.count(marker) != 1 || echo.source(marker) != sharedSourcePoolIP {
		t.Fatal("UDP association did not echo from the exact shared source")
	}
}

func sharedUDPDeny(t *testing.T, association *sharedUDPAssociation, echo *sharedUDPEcho, target *net.UDPAddr, marker string) {
	t.Helper()
	got, err := association.exchange(marker, target)
	if got || !errors.Is(err, os.ErrDeadlineExceeded) {
		t.Fatal("revoked UDP association did not complete a full send and time out")
	}
	sharedUDPWaitQuiet(t, echo, marker)
}

func sharedUDPAssertFinal(t *testing.T, echo *sharedUDPEcho, allowed, denied []string) {
	t.Helper()
	echo.mu.Lock()
	hits := make(map[string]int, len(echo.hits))
	sources := make(map[string]string, len(echo.sources))
	for marker, count := range echo.hits {
		hits[marker] = count
	}
	for marker, source := range echo.sources {
		sources[marker] = source
	}
	echo.mu.Unlock()
	expected := make(map[string]bool, len(allowed)+len(denied))
	for _, marker := range allowed {
		expected[marker] = true
		if hits[marker] != 1 || sources[marker] != sharedSourcePoolIP {
			t.Fatal("allowed UDP marker was missing, duplicated, or had the wrong source")
		}
	}
	for _, marker := range denied {
		if hits[marker] != 0 {
			t.Fatal("denied UDP marker reached the origin")
		}
	}
	for marker, count := range hits {
		if !expected[marker] || count != 1 {
			t.Fatal("origin received an unexpected or duplicated UDP marker")
		}
	}
}

func TestLiveSharedTeamAssociations(t *testing.T) {
	testLiveSharedTeamAssociations(t, false)
}

func TestLiveSharedTeamRestart(t *testing.T) {
	testLiveSharedTeamAssociations(t, true)
}

func testLiveSharedTeamAssociations(t *testing.T, restart bool) {
	if os.Getenv("ICESLAB_SHARED_SOURCE_ADAPTER_LIVE") != "1" {
		t.Skip("opt-in: requires private user/net namespaces and the pinned Xray payload")
	}
	verifyXHTTPLiveIsolation(t)
	verifySharedSourceLoopback(t)
	if os.Getenv("ICESLAB_XHTTP_XRAY_SHA256") != sharedSourceXraySHA256 {
		t.Fatal("the launcher did not supply the pinned Xray payload SHA256")
	}
	bin := verifyXHTTPLiveBinary(t)
	port, api := freePort(t), freePort(t)
	for api == port {
		api = freePort(t)
	}
	a := New(Config{ConfigPath: filepath.Join(t.TempDir(), "server.json"), BinaryPath: bin,
		Inbound: InboundConfig{ListenHost: "127.0.0.1", ApiPort: api}}, slog.New(slog.DiscardHandler))
	t.Cleanup(func() {
		if err := a.Stop(context.Background()); err != nil {
			t.Error(err)
		}
	})
	dns, err := json.Marshal(dto.DnsCfg{Servers: []dto.DnsServer{{Address: "127.0.0.1"}}})
	if err != nil || a.ApplyDns(dns) != nil {
		t.Fatal("cannot configure loopback DNS")
	}
	if err := a.ApplyIdentifiedInbound(sharedSourceBinding, port, []byte(`{"security":"none","subprotocol":"vless"}`)); err != nil {
		t.Fatal(err)
	}
	if !a.SharedSourceReady() {
		t.Fatal("running native Xray with a suitable binding did not advertise support")
	}
	echo := newSharedUDPEcho(t)
	target := echo.conn.LocalAddr().(*net.UDPAddr)
	users := [2]core.User{sharedSourceUsers[0], sharedSourceUsers[1]}
	if users[0].UserID == users[1].UserID || users[0].XrayUUID == users[1].XrayUUID {
		t.Fatal("UDP fixture owners or credentials overlap")
	}
	client := func(name string, user core.User) int {
		socks := freePort(t)
		cfg := fmt.Sprintf(`{
  "log":{"loglevel":"none"},
  "inbounds":[{"listen":"127.0.0.1","port":%d,"protocol":"socks","settings":{"udp":true}}],
  "outbounds":[{"protocol":"vless",
    "settings":{"vnext":[{"address":"127.0.0.1","port":%d,"users":[{"id":%q,"encryption":"none"}]}]},
	"streamSettings":{"network":"raw","security":"none"},
    "mux":{"enabled":true,"concurrency":8}}
  ]
}`, socks, port, user.XrayUUID)
		startSharedSourceCore(t, bin, name, []byte(cfg), socks)
		return socks
	}
	socksA, socksB := client("team-a", users[0]), client("team-b", users[1])
	deadlineA := time.Now().Add(30 * time.Second)
	deadlineB := time.Now().Add(60 * time.Second)
	if !deadlineA.Before(deadlineB) {
		t.Fatal("UDP leases must have different deadlines")
	}
	if err := a.AddUserOnSourceLease(users[0], sharedSourceBinding, sharedSourcePoolIP, 3, deadlineA); err != nil {
		t.Fatal("grant A")
	}
	if err := a.AddUserOnSourceLease(users[1], sharedSourceBinding, sharedSourcePoolIP, 3, deadlineB); err != nil {
		t.Fatal("grant B")
	}
	preRestartPID := 0
	if restart {
		a.mu.Lock()
		if a.proc == nil || !a.proc.Running() {
			a.mu.Unlock()
			t.Fatal("server Xray is not running before RestartSessions")
		}
		preRestartPID = a.proc.PID()
		a.mu.Unlock()
		// UDP mux sessions are not reported by LiveSessions. Use a separate
		// mux-disabled VLESS client and hold a real TCP stream instead.
		tcpOrigin, err := net.Listen("tcp4", "127.0.0.1:0")
		if err != nil {
			t.Fatal("listen TCP restart origin")
		}
		t.Cleanup(func() { _ = tcpOrigin.Close() })
		accepted := make(chan net.Conn, 1)
		originErr := make(chan error, 1)
		go func() {
			conn, err := tcpOrigin.Accept()
			if err != nil {
				originErr <- err
				return
			}
			host, _, splitErr := net.SplitHostPort(conn.RemoteAddr().String())
			if splitErr != nil || host != sharedSourcePoolIP {
				_ = conn.Close()
				originErr <- errors.New("TCP restart origin saw the wrong source")
				return
			}
			accepted <- conn
			_, _ = io.Copy(conn, conn)
		}()
		warmupPort := freePort(t)
		warmupConfig := fmt.Sprintf(`{
  "log":{"loglevel":"none"},
  "inbounds":[{"listen":"127.0.0.1","port":%d,"protocol":"socks",
    "settings":{"auth":"password","accounts":[{"user":"warmup","pass":"warmup"}]}}],
  "outbounds":[{"protocol":"vless","sendThrough":"127.0.0.2",
    "settings":{"vnext":[{"address":"127.0.0.1","port":%d,"users":[{"id":%q,"encryption":"none"}]}]},
    "streamSettings":{"network":"raw","security":"none"},
    "mux":{"enabled":false}}
  ]
}`, warmupPort, port, users[0].XrayUUID)
		startSharedSourceCore(t, bin, "team-a-restart-warmup", []byte(warmupConfig), warmupPort)
		warmup, err := socksDial(warmupPort, "warmup", "warmup", tcpOrigin.Addr().String())
		if err != nil {
			t.Fatal("open held TCP restart stream")
		}
		var originConn net.Conn
		select {
		case originConn = <-accepted:
		case err := <-originErr:
			_ = warmup.Close()
			t.Fatal("accept held TCP restart stream: ", err)
		case <-time.After(3 * time.Second):
			_ = warmup.Close()
			t.Fatal("held TCP restart stream did not reach the exact source")
		}
		_ = warmup.SetDeadline(time.Now().Add(3 * time.Second))
		if _, err := warmup.Write([]byte("restart-tcp")); err != nil {
			_ = warmup.Close()
			_ = originConn.Close()
			t.Fatal("write held TCP restart marker")
		}
		reply := make([]byte, len("restart-tcp"))
		if _, err := io.ReadFull(warmup, reply); err != nil || string(reply) != "restart-tcp" {
			_ = warmup.Close()
			_ = originConn.Close()
			t.Fatal("TCP restart origin did not echo the marker")
		}
		_ = warmup.SetDeadline(time.Time{})
		observed, err := a.LiveSessions(t.Context())
		if err != nil || observed.Ticket == "" {
			_ = warmup.Close()
			_ = originConn.Close()
			t.Fatal("LiveSessions did not return a restart ticket")
		}
		found := false
		restartAddress := ""
		for _, row := range observed.Rows {
			if row.Email == users[0].UserID && row.Address == "127.0.0.2" && !row.Removed {
				restartAddress = row.Address
				found = true
				break
			}
		}
		if !found {
			_ = warmup.Close()
			_ = originConn.Close()
			t.Fatal("LiveSessions did not expose the warmup source for owner A")
		}
		ok, err := a.RestartSessions(t.Context(), dto.RestartSessions{
			Ticket: observed.Ticket, Scope: "all-xray-connections", Engine: "xray",
			Email: users[0].UserID, Address: restartAddress,
		})
		if err != nil || !ok {
			_ = warmup.Close()
			_ = originConn.Close()
			t.Fatal("RestartSessions did not restart the live Xray process")
		}
		_ = warmup.Close()
		_ = originConn.Close()
		a.mu.Lock()
		postRestart := a.proc
		postRestartPID := 0
		if postRestart != nil && postRestart.Running() {
			postRestartPID = postRestart.PID()
		}
		a.mu.Unlock()
		if postRestartPID == 0 || postRestartPID == preRestartPID {
			t.Fatal("RestartSessions did not replace the server Xray process")
		}
		// Do not reuse the pre-restart client mux for the measured associations.
		socksA = client("team-a-after-restart", users[0])
		socksB = client("team-b-after-restart", users[1])
	}
	associationA := openSharedUDPAssociation(t, socksA)
	associationB := openSharedUDPAssociation(t, socksB)
	sharedUDPAllow(t, associationA, echo, target, "A-before")
	sharedUDPAllow(t, associationB, echo, target, "B-before")
	bBeforePeer := echo.peer("B-before")
	if bBeforePeer == "" {
		t.Fatal("origin did not record the B-before UDP endpoint")
	}
	a.mu.Lock()
	if a.proc == nil || !a.proc.Running() {
		a.mu.Unlock()
		t.Fatal("server Xray is not running")
	}
	pid := a.proc.PID()
	a.mu.Unlock()
	if err := a.RemoveUser(users[0].UserID); err != nil {
		t.Fatal("remove A")
	}
	a.mu.Lock()
	current := a.proc
	a.mu.Unlock()
	if current == nil || !current.Running() || current.PID() != pid {
		t.Fatal("removing A restarted or stopped the server Xray")
	}
	sharedUDPDeny(t, associationA, echo, target, "A-existing-after-remove")
	sharedUDPAllow(t, associationB, echo, target, "B-existing-after-remove")
	if echo.peer("B-existing-after-remove") != bBeforePeer {
		t.Fatal("RemoveUser(A) replaced B's existing UDP origin endpoint")
	}
	freshSocksA := client("team-a-fresh", users[0])
	freshSocksB := client("team-b-fresh", users[1])
	freshA := openSharedUDPAssociation(t, freshSocksA)
	freshB := openSharedUDPAssociation(t, freshSocksB)
	sharedUDPDeny(t, freshA, echo, target, "A-new-after-remove")
	sharedUDPAllow(t, freshB, echo, target, "B-new-after-remove")
	allowed := []string{"A-before", "B-before", "B-existing-after-remove", "B-new-after-remove"}
	sharedUDPAssertFinal(t, echo, allowed,
		[]string{"A-existing-after-remove", "A-new-after-remove"})
	a.mu.Lock()
	final := a.proc
	finalPID := 0
	if final != nil && final.Running() {
		finalPID = final.PID()
	}
	a.mu.Unlock()
	if finalPID != pid {
		t.Fatal("server Xray PID changed after old and new UDP associations")
	}
}
