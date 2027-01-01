//go:build linux

package server

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/node/internal/dto"
)

const (
	t28Loopback   = "127.0.0.1"
	t28Timeout    = 150 * time.Second
	t28XraySHA256 = "8255dd939c34cf966cc91517b6324dd3c8d0bcf49ffac8beca049a38c46845ed"
)

func TestLiveT28Transport(t *testing.T) {
	if os.Getenv("ICESLAB_T28_LIVE") != "1" || os.Getenv("ICESLAB_DIRECT_PRODUCT_LIVE") != "1" {
		t.Skip("opt-in: needs pinned Xray in isolated loopback namespaces")
	}
	if deadline, ok := t.Deadline(); !ok || time.Until(deadline) > t28Timeout {
		t.Fatal("use -test.timeout=150s for the live transport fixture")
	}
	ctx, cancel := context.WithTimeout(t.Context(), t28Timeout)
	defer cancel()
	binary := t28PinBinary(t, directProductCore(t))
	recordFirewall(t)

	inboundPort, apiPort := reserveU2LivePort(t), reserveU2LivePort(t)
	if inboundPort == apiPort {
		t.Fatal("the Xray inbound and API require distinct ports")
	}
	node := startU2LiveNode(t, binary, t.TempDir(), t28Loopback, inboundPort, apiPort)
	binding := uuid.NewString()
	inbound := dto.InboundDto{
		ID: binding, Name: binding, Port: inboundPort, Protocol: dto.ProtocolXray,
		Config: entryJSON(map[string]string{"inboundId": binding, "subprotocol": "vless", "network": "raw", "security": "none"}),
	}
	t28Post(t, node, "/applyInbounds", dto.ApplyInboundsRequest{Inbounds: []dto.InboundDto{inbound}})
	adapter := node.accepted[binding]
	if adapter == nil || !adapter.Healthy() {
		t.Fatal("Xray did not start the transport fixture inbound")
	}

	owner, ownerKey := uuid.NewString(), uuid.NewString()
	control, controlKey := uuid.NewString(), uuid.NewString()
	for _, subject := range []struct{ id, credential string }{{owner, ownerKey}, {control, controlKey}} {
		add := dto.AddUserRequest{
			UserID: subject.id, Username: subject.id, InboundIDs: &[]string{binding},
			Credentials: dto.ProtocolCredentials{XrayUUID: subject.credential},
		}
		t28Membership(t, node, reconcileRequest{UserID: subject.id, Revision: 1, Add: entryJSON(add)})
	}

	clientFor := func(protocol, origin, credential string) t28Tunnel {
		return t28StartTunnel(t, ctx, binary, inboundPort, protocol, origin, credential)
	}
	// The same TCP forwarding configuration used for measurements must lose
	// access on ACK. Keep an independent credential on that very listener.
	var hits atomic.Int64
	marker := uuid.NewString()
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/proof" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		hits.Add(1)
		_, _ = io.WriteString(w, marker)
	}))
	t.Cleanup(origin.Close)
	direct := origin.Listener.Addr().String()
	t28LoopbackPort(t, direct)
	ownerTunnel := clientFor("tcp", direct, ownerKey)
	controlTunnel := clientFor("tcp", direct, controlKey)
	httpTransport := &http.Transport{DisableKeepAlives: true}
	t.Cleanup(httpTransport.CloseIdleConnections)
	client := &http.Client{Transport: httpTransport, Timeout: 2 * time.Second}
	allow := func(endpoint string) {
		t.Helper()
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+endpoint+"/proof", nil)
		if err != nil {
			t.Fatal("cannot prepare local transport proof")
		}
		response, err := client.Do(req)
		if err != nil {
			t.Fatal("live transport proof could not reach the marker")
		}
		body, readErr := io.ReadAll(io.LimitReader(response.Body, int64(len(marker)+1)))
		closeErr := response.Body.Close()
		if response.StatusCode != http.StatusOK || readErr != nil || closeErr != nil || string(body) != marker {
			t.Fatal("live transport proof returned the wrong marker")
		}
	}
	allow(direct)
	allow(ownerTunnel.endpoint)
	allow(controlTunnel.endpoint)
	if hits.Load() != 3 {
		t.Fatal("unexpected marker deliveries before transport measurement")
	}

	t28MeasureTCP(t, func(origin string) string {
		return clientFor("tcp", origin, ownerKey).endpoint
	})
	var measuredUDPTunnel t28Tunnel
	checkMeasuredUDP := t28MeasureUDP(t, func(origin string) string {
		measuredUDPTunnel = clientFor("udp", origin, ownerKey)
		return measuredUDPTunnel.endpoint
	})

	allow(ownerTunnel.endpoint)
	allow(controlTunnel.endpoint)
	if hits.Load() != 5 {
		t.Fatal("unexpected marker deliveries before transport withdrawal")
	}
	checkUDPWithdrawal, checkUDPControl := t28PrepareUDPWithdrawalProof(t, func(origin, credential string) t28Tunnel {
		return clientFor("udp", origin, credential)
	}, ownerKey, controlKey, adapter.Healthy)
	t28Membership(t, node, reconcileRequest{UserID: owner, Revision: 2})
	checkUDPWithdrawal()
	if measuredUDPTunnel.ready == nil || !measuredUDPTunnel.ready() {
		t.Fatal("measured UDP tunnel stopped before withdrawal verification")
	}
	checkMeasuredUDP()
	if !measuredUDPTunnel.ready() {
		t.Fatal("measured UDP tunnel stopped during withdrawal verification")
	}
	checkUDPControl()
	allow(controlTunnel.endpoint)
	if !ownerTunnel.ready() || !adapter.Healthy() {
		t.Fatal("transport fixture stopped before checking withdrawal")
	}
	var connected atomic.Bool
	traced := httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{GotConn: func(info httptrace.GotConnInfo) {
		if !info.Reused {
			connected.Store(true)
		}
	}})
	req, err := http.NewRequestWithContext(traced, http.MethodGet, "http://"+ownerTunnel.endpoint+"/proof", nil)
	if err != nil {
		t.Fatal("cannot prepare revoked transport proof")
	}
	before := hits.Load()
	response, probeErr := client.Do(req)
	if response != nil {
		if response.Body.Close() != nil {
			t.Error("cannot close unexpected transport proof response")
		}
		t.Fatal("revoked transport reached HTTP")
	}
	if hits.Load() != before {
		t.Fatal("revoked transport reached the marker")
	}
	allow(direct)
	allow(controlTunnel.endpoint)
	if !u2Denied(probeErr, connected.Load(), ownerTunnel.ready() && adapter.Healthy()) || hits.Load() != before+2 {
		t.Fatal("revoked transport did not prove rejection with the origin and inbound live")
	}
}

func t28Post(t *testing.T, node *Server, path string, body any) *httptest.ResponseRecorder {
	t.Helper()
	request := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(entryJSON(body)))
	response := httptest.NewRecorder()
	node.routes().ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("transport fixture %s returned HTTP %d", path, response.Code)
	}
	return response
}

func t28Membership(t *testing.T, node *Server, command reconcileRequest) {
	t.Helper()
	response := t28Post(t, node, "/v2/reconcileUser", command)
	requireAWGMarker(t, response, true)
	var ack struct {
		OK       bool   `json:"ok"`
		UserID   string `json:"userId"`
		Revision int64  `json:"revision"`
	}
	if readStrictJSON(bytes.NewReader(response.Body.Bytes()), &ack) != nil || !ack.OK ||
		ack.UserID != command.UserID || ack.Revision != command.Revision {
		t.Fatal("transport fixture membership ACK did not match the request")
	}
}

func t28PinBinary(t *testing.T, binary string) string {
	t.Helper()
	file, err := os.OpenFile(binary, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		t.Fatal("cannot open the local Xray binary")
	}
	defer func() {
		if file.Close() != nil {
			t.Error("cannot close the local Xray binary")
		}
	}()
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() {
		t.Fatal("expected a regular local Xray binary")
	}
	path := filepath.Join(t.TempDir(), "xray")
	pinned, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o500)
	if err != nil {
		t.Fatal("cannot stage the local Xray binary")
	}
	hash := sha256.New()
	_, copyErr := io.Copy(io.MultiWriter(pinned, hash), file)
	closeErr := pinned.Close()
	if copyErr != nil || closeErr != nil || hex.EncodeToString(hash.Sum(nil)) != t28XraySHA256 {
		t.Fatal("expected the pinned Linux Xray 26.3.27 binary")
	}
	return path
}

func t28LoopbackPort(t *testing.T, endpoint string) int {
	t.Helper()
	addr, err := netip.ParseAddrPort(endpoint)
	if err != nil || addr.Addr().String() != t28Loopback || addr.Port() == 0 || addr.String() != endpoint {
		t.Fatal("expected a canonical IPv4 loopback endpoint")
	}
	return int(addr.Port())
}

type t28Tunnel struct {
	endpoint string
	ready    func() bool
}

func t28StartTunnel(t *testing.T, ctx context.Context, binary string, inboundPort int, protocol, origin, credential string) t28Tunnel {
	t.Helper()
	originPort := t28LoopbackPort(t, origin)
	var port int
	switch protocol {
	case "tcp":
		port = reserveU2LivePort(t)
	case "udp":
		socket, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
		if err != nil {
			t.Fatal("reserve transport UDP loopback port")
		}
		port = socket.LocalAddr().(*net.UDPAddr).Port
		if socket.Close() != nil {
			t.Fatal("release transport UDP loopback port")
		}
	default:
		t.Fatal("unsupported transport fixture protocol")
	}
	config := map[string]any{
		"log": map[string]string{"loglevel": "none"},
		"inbounds": []any{map[string]any{
			"listen": t28Loopback, "port": port, "protocol": "dokodemo-door",
			"settings": map[string]any{"address": t28Loopback, "port": originPort, "network": protocol},
		}},
		"outbounds": []any{map[string]any{
			"protocol": "vless",
			"settings": map[string]any{"vnext": []any{map[string]any{
				"address": t28Loopback, "port": inboundPort,
				"users": []any{map[string]string{"id": credential, "encryption": "none"}},
			}}},
			"streamSettings": map[string]string{"network": "raw", "security": "none"},
		}},
	}
	data, err := json.Marshal(config)
	path := filepath.Join(t.TempDir(), "client.json")
	if err != nil || os.WriteFile(path, data, 0o600) != nil {
		t.Fatal("prepare isolated transport client")
	}
	childCtx, cancel := context.WithCancel(ctx)
	cmd := exec.CommandContext(childCtx, binary, "run", "-c", path)
	cmd.Stdout, cmd.Stderr = io.Discard, io.Discard
	if cmd.Start() != nil {
		cancel()
		t.Fatal("start isolated transport client")
	}
	done := make(chan struct{})
	go func() {
		_ = cmd.Wait()
		close(done)
	}()
	t.Cleanup(func() {
		cancel()
		select {
		case <-done:
		case <-time.After(3 * time.Second):
			t.Error("transport client did not stop")
		}
	})

	ready := func() bool {
		select {
		case <-done:
			return false
		default:
			return t28OwnsSocket(cmd.Process.Pid, protocol, port)
		}
	}
	deadline := time.NewTimer(5 * time.Second)
	defer deadline.Stop()
	tick := time.NewTicker(25 * time.Millisecond)
	defer tick.Stop()
	for !ready() {
		select {
		case <-done:
			t.Fatal("isolated transport client exited before listening")
		case <-ctx.Done():
			t.Fatal("isolated transport client startup cancelled")
		case <-deadline.C:
			t.Fatal("isolated transport client did not own its loopback socket")
		case <-tick.C:
		}
	}
	return t28Tunnel{endpoint: net.JoinHostPort(t28Loopback, strconv.Itoa(port)), ready: ready}
}

// Reading procfs avoids creating a spurious TCP tunnel or treating an
// arbitrary listener (especially UDP) as readiness of this client.
func t28OwnsSocket(pid int, protocol string, port int) bool {
	proc := filepath.Join("/proc", strconv.Itoa(pid))
	rows, err := os.ReadFile(filepath.Join(proc, "net", protocol))
	if err != nil {
		return false
	}
	local := fmt.Sprintf("0100007F:%04X", port)
	state := "0A"
	if protocol == "udp" {
		state = "07"
	}
	sockets := make(map[string]bool)
	for _, row := range strings.Split(string(rows), "\n") {
		fields := strings.Fields(row)
		if len(fields) > 9 && fields[1] == local && fields[3] == state && fields[9] != "0" {
			sockets["socket:["+fields[9]+"]"] = true
		}
	}
	if len(sockets) == 0 {
		return false
	}
	fds, err := os.ReadDir(filepath.Join(proc, "fd"))
	if err != nil {
		return false
	}
	for _, fd := range fds {
		link, err := os.Readlink(filepath.Join(proc, "fd", fd.Name()))
		if err == nil && sockets[link] {
			return true
		}
	}
	return false
}
