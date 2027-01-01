//go:build linux

package server

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"net/netip"
	"net/url"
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
	"github.com/icecompany-tech/iceslab/apps/node/internal/core/xray"
	"github.com/icecompany-tech/iceslab/apps/node/internal/dto"
)

type u2LiveBinding struct {
	ID      uuid.UUID
	Address string
	Port    int
	Node    int
}

type u2LiveCommand struct {
	Node     int                 `json:"node"`
	UserID   uuid.UUID           `json:"userId"`
	Revision int64               `json:"revision"`
	Add      *dto.AddUserRequest `json:"add,omitempty"`
}

type u2LiveStage struct {
	Name     string          `json:"name"`
	Raw      []string        `json:"raw"`
	Commands []u2LiveCommand `json:"commands"`
}

type u2LiveHandoff struct {
	Users    [2]uuid.UUID
	Bindings [3]u2LiveBinding
	Stages   [4]u2LiveStage
}

type u2LiveRaw struct {
	Credential string
	Endpoints  map[string]struct{}
}

func u2LiveUUID(t *testing.T, raw string) uuid.UUID {
	t.Helper()
	id, err := uuid.Parse(raw)
	if err != nil || id == uuid.Nil || id.String() != raw {
		t.Fatal("U2 handoff contains a non-canonical UUID")
	}
	return id
}

func readU2LiveHandoff(t *testing.T) u2LiveHandoff {
	t.Helper()
	path := os.Getenv("ICESLAB_U2_HANDOFF")
	if !filepath.IsAbs(path) {
		t.Fatal("U2 handoff path must be absolute")
	}
	info, err := os.Lstat(path)
	parent, parentErr := os.Stat(filepath.Dir(path))
	if err != nil || parentErr != nil || !parent.IsDir() || parent.Mode().Perm() != 0700 || !info.Mode().IsRegular() || info.Mode().Perm() != 0600 || info.Size() <= 0 || info.Size() > 1<<20 {
		t.Fatal("U2 handoff must be a bounded regular 0600 file")
	}
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		t.Fatal("cannot open U2 handoff")
	}
	defer func() { _ = f.Close() }()
	opened, statErr := f.Stat()
	if statErr != nil || !os.SameFile(info, opened) || opened.Mode().Perm() != 0600 || opened.Size() != info.Size() {
		t.Fatal("U2 handoff changed while opening")
	}
	data, err := io.ReadAll(io.LimitReader(f, 1<<20+1))
	if err != nil || int64(len(data)) != info.Size() {
		t.Fatal("invalid U2 handoff length")
	}
	fields, err := readGREObject(strings.NewReader(string(data)), "version", "users", "bindings", "stages")
	if err != nil {
		t.Fatal("invalid U2 handoff object")
	}
	var version int
	if json.Unmarshal(fields["version"], &version) != nil || version != 1 {
		t.Fatal("invalid U2 handoff version")
	}
	var users []string
	if json.Unmarshal(fields["users"], &users) != nil || len(users) != 2 {
		t.Fatal("U2 handoff must contain two users")
	}
	h := u2LiveHandoff{Users: [2]uuid.UUID{u2LiveUUID(t, users[0]), u2LiveUUID(t, users[1])}}
	if h.Users[0] == h.Users[1] {
		t.Fatal("U2 handoff users are not distinct")
	}
	var bindings []struct {
		ID      string `json:"id"`
		Address string `json:"address"`
		Port    int    `json:"port"`
		Node    int    `json:"node"`
	}
	if json.Unmarshal(fields["bindings"], &bindings) != nil || len(bindings) != 3 {
		t.Fatal("U2 handoff must contain three bindings")
	}
	seenIDs := make(map[uuid.UUID]bool, len(bindings))
	seenEndpoints := make(map[string]bool, len(bindings))
	for i, b := range bindings {
		id := u2LiveUUID(t, b.ID)
		ip, err := netip.ParseAddr(b.Address)
		if err != nil || !ip.Is4() || !strings.HasPrefix(ip.String(), "192.0.2.") || b.Port < 1 || b.Port > 65535 || b.Node < 0 || b.Node > 1 {
			t.Fatal("invalid U2 binding endpoint")
		}
		key := net.JoinHostPort(ip.String(), strconv.Itoa(b.Port))
		if seenIDs[id] || seenEndpoints[key] {
			t.Fatal("duplicate U2 binding")
		}
		seenIDs[id], seenEndpoints[key] = true, true
		h.Bindings[i] = u2LiveBinding{ID: id, Address: ip.String(), Port: b.Port, Node: b.Node}
	}
	if h.Bindings[0].Node != 0 || h.Bindings[1].Node != 1 || h.Bindings[2].Node != 1 {
		t.Fatal("U2 bindings have an unexpected node layout")
	}
	var stages []u2LiveStage
	if json.Unmarshal(fields["stages"], &stages) != nil || len(stages) != 4 {
		t.Fatal("U2 handoff must contain four stages")
	}
	wantNames := [...]string{"wide", "narrow", "selected", "cleared"}
	for i, stage := range stages {
		if stage.Name != wantNames[i] || len(stage.Raw) != 2 || len(stage.Commands) != 4 {
			t.Fatal("invalid U2 stage shape")
		}
		seen := [2][2]bool{}
		for _, cmd := range stage.Commands {
			if cmd.Node < 0 || cmd.Node > 1 || cmd.Revision != int64(i+1) {
				t.Fatal("invalid U2 command revision")
			}
			user := -1
			for j := range h.Users {
				if cmd.UserID == h.Users[j] {
					user = j
				}
			}
			if user < 0 || seen[cmd.Node][user] {
				t.Fatal("U2 stage does not contain one command per node and user")
			}
			seen[cmd.Node][user] = true
			if cmd.Add != nil {
				if cmd.Add.UserID != cmd.UserID.String() || cmd.Add.Credentials.XrayUUID == "" || cmd.Add.InboundIDs == nil || len(*cmd.Add.InboundIDs) == 0 {
					t.Fatal("invalid U2 add command")
				}
				for _, binding := range *cmd.Add.InboundIDs {
					id := u2LiveUUID(t, binding)
					found := false
					for _, b := range h.Bindings {
						found = found || b.ID == id && b.Node == cmd.Node
					}
					if !found {
						t.Fatal("U2 command names a binding on another node")
					}
				}
			}
		}
		for node := range seen {
			for user := range seen[node] {
				if !seen[node][user] {
					t.Fatal("U2 stage command pair is missing")
				}
			}
		}
		h.Stages[i] = stage
	}
	return h
}

func parseU2LiveRaw(t *testing.T, raw string, user int, stage int, h u2LiveHandoff) u2LiveRaw {
	t.Helper()
	want := make(map[string]struct{})
	if user == 1 || stage == 3 {
		want[net.JoinHostPort(h.Bindings[1].Address, strconv.Itoa(h.Bindings[1].Port))] = struct{}{}
	} else {
		want[net.JoinHostPort(h.Bindings[0].Address, strconv.Itoa(h.Bindings[0].Port))] = struct{}{}
		want[net.JoinHostPort(h.Bindings[1].Address, strconv.Itoa(h.Bindings[1].Port))] = struct{}{}
		if stage == 0 {
			want[net.JoinHostPort(h.Bindings[2].Address, strconv.Itoa(h.Bindings[2].Port))] = struct{}{}
		}
	}
	lines := strings.Split(strings.TrimSpace(raw), "\n")
	if len(lines) != len(want) {
		t.Fatal("U2 raw publication has an unexpected line count")
	}
	parsed := u2LiveRaw{Endpoints: make(map[string]struct{}, len(lines))}
	for _, line := range lines {
		u, err := url.Parse(strings.TrimSpace(line))
		if err != nil || u.Scheme != "vless" || u.User == nil || u.Host == "" || u.Hostname() == "" || u.Port() == "" {
			t.Fatal("U2 raw publication contains an invalid VLESS URI")
		}
		q, err := url.ParseQuery(u.RawQuery)
		if err != nil {
			t.Fatal("U2 raw publication has malformed query parameters")
		}
		if q.Get("type") != "raw" || q.Get("security") != "none" || q.Get("flow") != "" {
			t.Fatal("U2 raw publication has unexpected transport options")
		}
		key := net.JoinHostPort(u.Hostname(), u.Port())
		if _, ok := want[key]; !ok {
			t.Fatal("U2 raw publication has an unexpected or duplicate endpoint")
		}
		credential := u.User.Username()
		parsedCredential, err := uuid.Parse(credential)
		if err != nil || parsedCredential != h.Users[user] || parsedCredential.String() != credential {
			t.Fatal("U2 raw publication has an invalid credential")
		}
		if _, exists := parsed.Endpoints[key]; exists {
			t.Fatal("U2 raw publication has an unexpected or duplicate endpoint")
		}
		if parsed.Credential == "" {
			parsed.Credential = credential
		} else if parsed.Credential != credential {
			t.Fatal("U2 raw publication changed credentials between endpoints")
		}
		parsed.Endpoints[key] = struct{}{}
	}
	if len(parsed.Endpoints) != len(want) {
		t.Fatal("U2 raw publication omitted an expected endpoint")
	}
	return parsed
}

func reserveU2LivePort(t *testing.T) int {
	t.Helper()
	l, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal("reserve U2 loopback port")
	}
	port := l.Addr().(*net.TCPAddr).Port
	if err := l.Close(); err != nil {
		t.Fatal("release U2 loopback port")
	}
	return port
}

func startU2LiveNode(t *testing.T, binary, dir, listenHost string, listenPort, apiPort int) *Server {
	t.Helper()
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal("cannot create U2 node directory")
	}
	a := xray.New(xray.Config{BinaryPath: binary, ConfigPath: filepath.Join(dir, "server.json"), Inbound: xray.InboundConfig{
		ListenHost: listenHost, ListenPort: listenPort, ApiPort: apiPort, Network: "raw", Security: "none",
	}}, slog.New(slog.DiscardHandler))
	if a.CoreVersion() != "26.3.27" {
		t.Fatal("expected Xray 26.3.27")
	}
	t.Cleanup(func() { _ = a.Stop(context.Background()) })
	s := newServerWith(t, a)
	s.cfg.InboundsStorePath = filepath.Join(dir, "inbounds.json")
	s.revisions = newUserRevisionStore(s.cfg.InboundsStorePath)
	s.cfg.AWGAbsent = func() bool { return true }
	return s
}

func runU2LiveStage(t *testing.T, binary string, h u2LiveHandoff, stage int, control string) {
	t.Helper()
	parsed := [3]u2LiveRaw{
		parseU2LiveRaw(t, h.Stages[stage].Raw[0], 0, stage, h),
		parseU2LiveRaw(t, h.Stages[stage].Raw[1], 1, stage, h),
		{Credential: control},
	}
	targetHits := new(atomic.Int64)
	marker := "u2-host-selection-loopback"
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		targetHits.Add(1)
		_, _ = io.WriteString(w, marker)
	}))
	defer target.Close()
	dir := t.TempDir()
	var listeners []map[string]any
	var outbounds []map[string]any
	var rules []map[string]any
	clients := make([]*http.Client, 0, 9)
	usedPorts := make(map[int]bool)
	for user := range parsed {
		for binding := range h.Bindings {
			socksPort := reserveU2LivePort(t)
			for usedPorts[socksPort] {
				socksPort = reserveU2LivePort(t)
			}
			usedPorts[socksPort] = true
			inTag := "u2-in-" + strconv.Itoa(user) + "-" + strconv.Itoa(binding)
			outTag := "u2-out-" + strconv.Itoa(user) + "-" + strconv.Itoa(binding)
			listeners = append(listeners, map[string]any{"listen": "127.0.0.1", "port": socksPort, "tag": inTag, "protocol": "socks"})
			outbounds = append(outbounds, map[string]any{"tag": outTag, "protocol": "vless", "settings": map[string]any{"vnext": []any{map[string]any{
				"address": h.Bindings[binding].Address, "port": h.Bindings[binding].Port,
				"users": []any{map[string]string{"id": parsed[user].Credential, "encryption": "none"}},
			}}}, "streamSettings": map[string]string{"network": "raw", "security": "none"}})
			rules = append(rules, map[string]any{"type": "field", "inboundTag": []string{inTag}, "outboundTag": outTag})
			tr := &http.Transport{Proxy: http.ProxyURL(&url.URL{Scheme: "socks5", Host: net.JoinHostPort("127.0.0.1", strconv.Itoa(socksPort))}), DisableKeepAlives: true}
			t.Cleanup(tr.CloseIdleConnections)
			clients = append(clients, &http.Client{Transport: tr, Timeout: time.Second})
		}
	}
	clientPath := filepath.Join(dir, "client.json")
	if err := os.WriteFile(clientPath, entryJSON(map[string]any{"log": map[string]string{"loglevel": "none"}, "inbounds": listeners, "outbounds": outbounds, "routing": map[string]any{"rules": rules}}), 0600); err != nil {
		t.Fatal("cannot write U2 client config")
	}
	client := exec.CommandContext(t.Context(), binary, "run", "-c", clientPath)
	client.Stdout, client.Stderr = io.Discard, io.Discard
	if err := client.Start(); err != nil {
		t.Fatal("cannot start U2 client")
	}
	defer func() { _ = client.Process.Kill(); _ = client.Wait() }()
	// A direct TCP connect to each SOCKS listener is sufficient to wait for the
	// client core; the actual HTTP probes below still prove every VLESS route.
	for _, l := range listeners {
		addr := net.JoinHostPort("127.0.0.1", strconv.Itoa(l["port"].(int)))
		until := time.Now().Add(5 * time.Second)
		for {
			conn, err := net.DialTimeout("tcp4", addr, 200*time.Millisecond)
			if err == nil {
				_ = conn.Close()
				break
			}
			if time.Now().After(until) {
				t.Fatal("U2 client SOCKS listener unavailable")
			}
			time.Sleep(25 * time.Millisecond)
		}
	}
	fetch := func(i int) (bool, bool, error) {
		var connected atomic.Bool
		trace := &httptrace.ClientTrace{GotConn: func(httptrace.GotConnInfo) { connected.Store(true) }}
		req, err := http.NewRequestWithContext(httptrace.WithClientTrace(t.Context(), trace), http.MethodGet, target.URL, nil)
		if err != nil {
			t.Fatal("U2 invalid probe URL")
		}
		res, err := clients[i].Do(req)
		if err != nil {
			return false, connected.Load(), err
		}
		body, readErr := io.ReadAll(io.LimitReader(res.Body, 128))
		closeErr := res.Body.Close()
		return readErr == nil && closeErr == nil && res.StatusCode == http.StatusOK && string(body) == marker, connected.Load(), nil
	}
	requireMarker := func(index int) {
		t.Helper()
		until := time.Now().Add(5 * time.Second)
		for {
			ok, _, _ := fetch(index)
			if ok {
				return
			}
			if time.Now().After(until) {
				t.Fatalf("U2 marker missing at stage %d, probe %d", stage, index)
			}
			time.Sleep(25 * time.Millisecond)
		}
	}
	allowed := func(user, binding int) bool {
		if user == 1 || stage == 3 {
			return binding == 1
		}
		return binding < 2 || stage == 0 && binding == 2
	}
	// The third credential is a local control and never appears in /sub.
	// Exercise the exact same listener before and after every denied request.
	for binding := range h.Bindings {
		controlIndex := 2*len(h.Bindings) + binding
		requireMarker(controlIndex)
		for user := range h.Users {
			index := user*len(h.Bindings) + binding
			if allowed(user, binding) {
				requireMarker(index)
				continue
			}
			before := targetHits.Load()
			_, connected, probeErr := fetch(index)
			if targetHits.Load() != before {
				t.Fatal("U2 denied VLESS route reached marker")
			}
			live, _, _ := fetch(controlIndex)
			if !u2Denied(probeErr, connected, live) || targetHits.Load() != before+1 {
				t.Fatalf("U2 inconclusive rejection stage=%d probe=%d connected=%t live=%t closed=%t", stage, index, connected, live, errors.Is(probeErr, io.EOF) || errors.Is(probeErr, syscall.ECONNRESET))
			}
		}
	}
}

// Only a closed data stream may count as denial. A failed proxy setup,
// dead listener, stalled request or malformed HTTP message proves nothing.
func TestU2DenialRequiresLiveControl(t *testing.T) {
	for _, tc := range []struct {
		err                  error
		proxy, control, want bool
	}{
		{io.EOF, true, true, true},
		{&url.Error{Op: "Get", Err: syscall.ECONNRESET}, true, true, true},
		{io.EOF, false, true, false},
		{io.EOF, true, false, false},
		{context.DeadlineExceeded, true, true, false},
		{syscall.ECONNREFUSED, true, true, false},
		{io.ErrUnexpectedEOF, true, true, false},
		{nil, true, true, false},
	} {
		if u2Denied(tc.err, tc.proxy, tc.control) != tc.want {
			t.Error("U2 denial misclassified a transport or control result")
		}
	}
}

func u2Denied(err error, proxy, control bool) bool {
	return proxy && control && (errors.Is(err, io.EOF) || errors.Is(err, syscall.ECONNRESET))
}

func TestLiveU2HostSelection(t *testing.T) {
	if os.Getenv("ICESLAB_DIRECT_PRODUCT_LIVE") != "1" || os.Getenv("ICESLAB_U2_HANDOFF") == "" {
		t.Skip("opt-in: requires isolated namespaces, pinned Xray 26.3.27 and U2 handoff")
	}
	binary := directProductCore(t)
	recordFirewall(t)
	h := readU2LiveHandoff(t)
	root := t.TempDir()
	servers := [2]*Server{
		startU2LiveNode(t, binary, filepath.Join(root, "node0"), h.Bindings[0].Address, h.Bindings[0].Port, reserveU2LivePort(t)),
		startU2LiveNode(t, binary, filepath.Join(root, "node1"), h.Bindings[1].Address, h.Bindings[1].Port, reserveU2LivePort(t)),
	}
	push := func(node int, bindings ...u2LiveBinding) {
		t.Helper()
		inbounds := make([]dto.InboundDto, 0, len(bindings))
		for _, b := range bindings {
			inbounds = append(inbounds, dto.InboundDto{ID: b.ID.String(), Name: b.ID.String(), Protocol: dto.ProtocolXray, Port: b.Port,
				Config: entryJSON(map[string]string{"inboundId": b.ID.String(), "network": "raw", "security": "none", "subprotocol": "vless"})})
		}
		entryCall(t, servers[node], "/applyInbounds", dto.ApplyInboundsRequest{Inbounds: inbounds}, "", http.StatusOK)
	}
	push(0, h.Bindings[0])
	push(1, h.Bindings[1], h.Bindings[2])
	control := uuid.NewString()
	for node, server := range servers {
		var ids []string
		for _, b := range h.Bindings {
			if b.Node == node {
				ids = append(ids, b.ID.String())
			}
		}
		add := dto.AddUserRequest{UserID: control, Username: control, InboundIDs: &ids, Credentials: dto.ProtocolCredentials{XrayUUID: control}}
		req := reconcileRequest{UserID: control, Revision: 1, Add: entryJSON(add)}
		requireAWGMarker(t, entryCall(t, server, "/v2/reconcileUser", req, "", http.StatusOK), true)
	}
	for stageIndex, stage := range h.Stages {
		for _, cmd := range stage.Commands {
			var add json.RawMessage
			if cmd.Add != nil {
				var err error
				add, err = json.Marshal(cmd.Add)
				if err != nil {
					t.Fatal("encode U2 add command")
				}
			}
			request := reconcileRequest{UserID: cmd.UserID.String(), Revision: cmd.Revision, Add: add}
			requireAWGMarker(t, entryCall(t, servers[cmd.Node], "/v2/reconcileUser", request, "", http.StatusOK), true)
		}
		runU2LiveStage(t, binary, h, stageIndex, control)
	}
}
