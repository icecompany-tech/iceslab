//go:build linux

package server

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"net/netip"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/node/internal/dto"
)

type dedicatedOperatorBindingWire struct {
	ID      string `json:"id"`
	Node    int    `json:"node"`
	Address string `json:"address"`
	Port    int    `json:"port"`
}

type dedicatedOperatorLiveHandoff struct {
	Users    [2]uuid.UUID
	Bindings [2]u2LiveBinding
	Stages   [6]u2LiveStage
}

func TestLiveDedicatedOperatorScope(t *testing.T) {
	if os.Getenv("ICESLAB_DIRECT_PRODUCT_LIVE") != "1" || os.Getenv("ICESLAB_DEDICATED_HANDOFF") == "" {
		t.Skip("opt-in: requires an isolated Xray direct-product namespace and dedicated handoff")
	}
	binary := directProductCore(t)
	recordFirewall(t)
	h := readDedicatedOperatorHandoff(t)
	root := t.TempDir()
	server := startU2LiveNode(t, binary, filepath.Join(root, "node0"), h.Bindings[0].Address, h.Bindings[0].Port, reserveU2LivePort(t))
	push := make([]dto.InboundDto, 0, len(h.Bindings))
	for _, binding := range h.Bindings {
		push = append(push, dto.InboundDto{
			ID: binding.ID.String(), Name: binding.ID.String(), Protocol: dto.ProtocolXray, Port: binding.Port,
			Config: entryJSON(map[string]string{"inboundId": binding.ID.String(), "network": "raw", "security": "none", "subprotocol": "vless"}),
		})
	}
	entryCall(t, server, "/applyInbounds", dto.ApplyInboundsRequest{Inbounds: push}, "", http.StatusOK)
	control := uuid.New()
	controlIDs := []string{h.Bindings[0].ID.String(), h.Bindings[1].ID.String()}
	controlRequest := reconcileRequest{UserID: control.String(), Revision: 1, Add: entryJSON(dto.AddUserRequest{
		UserID: control.String(), Username: control.String(), InboundIDs: &controlIDs,
		Credentials: dto.ProtocolCredentials{XrayUUID: control.String()},
	})}
	requireAWGMarker(t, entryCall(t, server, "/v2/reconcileUser", controlRequest, "", http.StatusOK), true)

	for stageIndex, stage := range h.Stages {
		for _, command := range stage.Commands {
			var add json.RawMessage
			if command.Add != nil {
				var err error
				add, err = json.Marshal(command.Add)
				if err != nil {
					t.Fatal("encode dedicated operator add command")
				}
			}
			requireAWGMarker(t, entryCall(t, server, "/v2/reconcileUser", reconcileRequest{
				UserID: command.UserID.String(), Revision: command.Revision, Add: add,
			}, "", http.StatusOK), true)
		}
		runDedicatedOperatorLiveStage(t, binary, h, control, stageIndex)
	}
}

func readDedicatedOperatorHandoff(t *testing.T) dedicatedOperatorLiveHandoff {
	t.Helper()
	path := os.Getenv("ICESLAB_DEDICATED_HANDOFF")
	if !filepath.IsAbs(path) {
		t.Fatal("dedicated handoff path must be absolute")
	}
	info, err := os.Lstat(path)
	parent, parentErr := os.Lstat(filepath.Dir(path))
	if err != nil || parentErr != nil || !parent.IsDir() || parent.Mode().Perm() != 0700 || !info.Mode().IsRegular() || info.Mode().Perm() != 0600 || info.Size() <= 0 || info.Size() > 1<<20 {
		t.Fatal("dedicated handoff must be a bounded regular 0600 file in a 0700 directory")
	}
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		t.Fatal("cannot open dedicated handoff")
	}
	defer func() { _ = f.Close() }()
	opened, statErr := f.Stat()
	if statErr != nil || !os.SameFile(info, opened) || opened.Mode().Perm() != 0600 || opened.Size() != info.Size() {
		t.Fatal("dedicated handoff changed while opening")
	}
	data, err := io.ReadAll(io.LimitReader(f, 1<<20+1))
	if err != nil || int64(len(data)) != info.Size() {
		t.Fatal("invalid dedicated handoff length")
	}
	fields, err := readGREObject(bytes.NewReader(data), "version", "bindings", "users", "stages")
	if err != nil {
		t.Fatal("invalid dedicated handoff object")
	}
	var version int
	if decodeDedicatedJSON(fields["version"], &version) != nil || version != 1 {
		t.Fatal("invalid dedicated handoff version")
	}
	var users []string
	if decodeDedicatedJSON(fields["users"], &users) != nil || len(users) != 2 {
		t.Fatal("dedicated handoff must contain two users")
	}
	h := dedicatedOperatorLiveHandoff{Users: [2]uuid.UUID{u2LiveUUID(t, users[0]), u2LiveUUID(t, users[1])}}
	if h.Users[0] == h.Users[1] {
		t.Fatal("dedicated handoff users are not distinct")
	}
	var bindings []dedicatedOperatorBindingWire
	if decodeDedicatedJSON(fields["bindings"], &bindings) != nil || len(bindings) != 2 {
		t.Fatal("dedicated handoff must contain two bindings")
	}
	seenIDs := make(map[uuid.UUID]bool, len(bindings))
	seenEndpoints := make(map[string]bool, len(bindings))
	for i, binding := range bindings {
		id := u2LiveUUID(t, binding.ID)
		address, err := netip.ParseAddr(binding.Address)
		if err != nil || !address.Is4() || address.String() != "127.0.0.1" || binding.Node != 0 || binding.Port != 24443+i {
			t.Fatal("invalid dedicated handoff binding endpoint")
		}
		endpoint := net.JoinHostPort(address.String(), strconv.Itoa(binding.Port))
		if seenIDs[id] || seenEndpoints[endpoint] {
			t.Fatal("duplicate dedicated handoff binding")
		}
		seenIDs[id], seenEndpoints[endpoint] = true, true
		h.Bindings[i] = u2LiveBinding{ID: id, Address: address.String(), Port: binding.Port, Node: 0}
	}
	var stages []u2LiveStage
	if decodeDedicatedJSON(fields["stages"], &stages) != nil || len(stages) != len(h.Stages) {
		t.Fatal("dedicated handoff must contain six stages")
	}
	wantNames := [...]string{"initial", "reserved", "expired", "withdrawing", "released", "resold"}
	for i, stage := range stages {
		if stage.Name != wantNames[i] || len(stage.Raw) != 2 || len(stage.Commands) != 2 {
			t.Fatal("invalid dedicated handoff stage shape")
		}
		seenUsers := [2]bool{}
		for _, command := range stage.Commands {
			if command.Node != 0 || command.Revision != int64(i+1) || command.UserID == uuid.Nil {
				t.Fatal("invalid dedicated handoff command revision")
			}
			user := -1
			for j := range h.Users {
				if command.UserID == h.Users[j] {
					user = j
				}
			}
			if user < 0 || seenUsers[user] || command.Add == nil || command.Add.UserID != command.UserID.String() || command.Add.Credentials.XrayUUID != command.UserID.String() || command.Add.InboundIDs == nil {
				t.Fatal("dedicated handoff command does not identify its user")
			}
			wantIDs := []string{h.Bindings[1].ID.String()}
			if user == 0 && i == 0 {
				wantIDs = []string{h.Bindings[0].ID.String(), h.Bindings[1].ID.String()}
			}
			if !sameDedicatedOperatorIDs(*command.Add.InboundIDs, wantIDs) {
				t.Fatal("dedicated handoff command has an unexpected inbound scope")
			}
			seenUsers[user] = true
		}
		if !seenUsers[0] || !seenUsers[1] {
			t.Fatal("dedicated handoff stage is missing a user command")
		}
		for user := range h.Users {
			parseDedicatedOperatorRaw(t, stage.Raw[user], h.Users[user], h.Bindings, user == 0 && i == 0)
		}
		h.Stages[i] = stage
	}
	return h
}

func decodeDedicatedJSON(raw json.RawMessage, dst any) error {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(dst); err != nil {
		return err
	}
	if err := decoder.Decode(new(json.RawMessage)); err != io.EOF {
		if err == nil {
			return errors.New("trailing JSON")
		}
		return err
	}
	return nil
}

func sameDedicatedOperatorIDs(got, want []string) bool {
	if len(got) != len(want) {
		return false
	}
	seen := make(map[string]bool, len(got))
	for _, id := range got {
		if seen[id] {
			return false
		}
		seen[id] = true
	}
	for _, id := range want {
		if !seen[id] {
			return false
		}
	}
	return true
}

func parseDedicatedOperatorRaw(t *testing.T, raw string, user uuid.UUID, bindings [2]u2LiveBinding, wide bool) {
	t.Helper()
	want := map[string]bool{net.JoinHostPort(bindings[1].Address, strconv.Itoa(bindings[1].Port)): true}
	if wide {
		want[net.JoinHostPort(bindings[0].Address, strconv.Itoa(bindings[0].Port))] = true
	}
	lines := strings.Split(strings.TrimSpace(raw), "\n")
	if len(lines) != len(want) {
		t.Fatal("dedicated raw publication has an unexpected line count")
	}
	seen := make(map[string]bool, len(lines))
	for _, line := range lines {
		parsed, err := url.Parse(strings.TrimSpace(line))
		if err != nil || parsed.Scheme != "vless" || parsed.User == nil || parsed.Hostname() != "127.0.0.1" || parsed.Path != "" {
			t.Fatal("dedicated raw publication has an invalid VLESS URI")
		}
		if _, hasPassword := parsed.User.Password(); hasPassword || parsed.User.String() != user.String() || parsed.Port() == "" {
			t.Fatal("dedicated raw publication has an invalid credential")
		}
		query, err := url.ParseQuery(parsed.RawQuery)
		if err != nil || len(query) != 3 || !slices.Equal(query["type"], []string{"raw"}) || !slices.Equal(query["security"], []string{"none"}) || !slices.Equal(query["encryption"], []string{"none"}) {
			t.Fatal("dedicated raw publication has unexpected transport options")
		}
		endpoint := net.JoinHostPort(parsed.Hostname(), parsed.Port())
		if !want[endpoint] || seen[endpoint] {
			t.Fatal("dedicated raw publication has an unexpected endpoint")
		}
		seen[endpoint] = true
	}
}

func runDedicatedOperatorLiveStage(t *testing.T, binary string, h dedicatedOperatorLiveHandoff, control uuid.UUID, stage int) {
	t.Helper()
	var hits atomic.Int64
	marker := "dedicated-operator-live-loopback"
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		_, _ = io.WriteString(w, marker)
	}))
	defer target.Close()
	root := t.TempDir()
	if err := os.Chmod(root, 0700); err != nil {
		t.Fatal("protect dedicated operator client directory")
	}
	credentials := [3]uuid.UUID{h.Users[0], h.Users[1], control}
	clients := [3][2]*http.Client{}
	var listeners, outbounds, rules []map[string]any
	for user := range credentials {
		for binding := range h.Bindings {
			socksPort := reserveU2LivePort(t)
			inTag := "dedicated-in-" + strconv.Itoa(user) + "-" + strconv.Itoa(binding)
			outTag := "dedicated-out-" + strconv.Itoa(user) + "-" + strconv.Itoa(binding)
			listeners = append(listeners, map[string]any{"listen": "127.0.0.1", "port": socksPort, "tag": inTag, "protocol": "socks"})
			outbounds = append(outbounds, map[string]any{"tag": outTag, "protocol": "vless", "settings": map[string]any{"vnext": []any{map[string]any{
				"address": h.Bindings[binding].Address, "port": h.Bindings[binding].Port, "users": []any{map[string]string{"id": credentials[user].String(), "encryption": "none"}},
			}}}, "streamSettings": map[string]string{"network": "raw", "security": "none"}})
			rules = append(rules, map[string]any{"type": "field", "inboundTag": []string{inTag}, "outboundTag": outTag})
			transport := &http.Transport{Proxy: http.ProxyURL(&url.URL{Scheme: "socks5", Host: net.JoinHostPort("127.0.0.1", strconv.Itoa(socksPort))}), DisableKeepAlives: true}
			t.Cleanup(transport.CloseIdleConnections)
			clients[user][binding] = &http.Client{Transport: transport, Timeout: time.Second}
		}
	}
	clientPath := filepath.Join(root, "client.json")
	if err := os.WriteFile(clientPath, entryJSON(map[string]any{"log": map[string]string{"loglevel": "none"}, "inbounds": listeners, "outbounds": outbounds, "routing": map[string]any{"rules": rules}}), 0600); err != nil {
		t.Fatal("write dedicated operator client config")
	}
	info, err := os.Lstat(clientPath)
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm() != 0600 {
		t.Fatal("dedicated operator client config is not a private regular file")
	}
	clientProcess := exec.CommandContext(t.Context(), binary, "run", "-c", clientPath)
	clientProcess.Stdout, clientProcess.Stderr = io.Discard, io.Discard
	if err := clientProcess.Start(); err != nil {
		t.Fatal("cannot start dedicated operator client")
	}
	defer func() { _ = clientProcess.Process.Kill(); _ = clientProcess.Wait() }()
	for binding := range h.Bindings {
		waitDedicatedOperatorRoute(t, clients[2][binding], target.URL, marker)
	}
	fetch := func(user, binding int) (bool, bool, error) {
		var connected atomic.Bool
		trace := &httptrace.ClientTrace{GotConn: func(httptrace.GotConnInfo) { connected.Store(true) }}
		req, err := http.NewRequestWithContext(httptrace.WithClientTrace(t.Context(), trace), http.MethodGet, target.URL, nil)
		if err != nil {
			t.Fatal("invalid dedicated operator probe URL")
		}
		res, err := clients[user][binding].Do(req)
		if err != nil {
			return false, connected.Load(), err
		}
		body, readErr := io.ReadAll(io.LimitReader(res.Body, 128))
		closeErr := res.Body.Close()
		return readErr == nil && closeErr == nil && res.StatusCode == http.StatusOK && string(body) == marker, connected.Load(), nil
	}
	allowed := func(user, binding int) bool {
		return binding == 1 || user == 0 && stage == 0 && binding == 0
	}
	for binding := range h.Bindings {
		for attempt := 0; attempt < 4; attempt++ {
			ok, _, err := fetch(2, binding)
			if !ok {
				t.Fatalf("dedicated control route failed at stage %d port %d attempt %d: %v", stage, binding, attempt, err)
			}
		}
		for user := 0; user < 2; user++ {
			if allowed(user, binding) {
				for attempt := 0; attempt < 4; attempt++ {
					ok, _, err := fetch(user, binding)
					if !ok {
						t.Fatalf("dedicated allowed route failed at stage %d user %d port %d attempt %d: %v", stage, user, binding, attempt, err)
					}
				}
				continue
			}
			for attempt := 0; attempt < 4; attempt++ {
				before := hits.Load()
				_, connected, probeErr := fetch(user, binding)
				if hits.Load() != before {
					t.Fatal("dedicated denied route reached the marker")
				}
				controlOK, _, _ := fetch(2, binding)
				if !u2Denied(probeErr, connected, controlOK) || hits.Load() != before+1 {
					t.Fatalf("dedicated route denial lacked a live positive control at stage %d user %d port %d attempt %d", stage, user, binding, attempt)
				}
			}
		}
	}
}

func waitDedicatedOperatorRoute(t *testing.T, client *http.Client, target, marker string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		response, err := client.Get(target)
		if err == nil {
			body, readErr := io.ReadAll(io.LimitReader(response.Body, 128))
			closeErr := response.Body.Close()
			if readErr == nil && closeErr == nil && response.StatusCode == http.StatusOK && string(body) == marker {
				return
			}
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatal("dedicated operator client route did not become live")
}
