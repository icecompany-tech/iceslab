package parity_test

import (
	"context"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/app"
	fleet "github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/contract"
)

// runE4PersonalMTLSBridge is opt-in because its node half is supplied by the
// isolated runner. Files are only PKI/identity material and lifecycle markers;
// the personal-source command itself always travels over production mTLS.
func registerE4PersonalRelay(t *testing.T, f productAccessOperator, fixture productAccessFixture, dir string) {
	t.Helper()
	root := validateE4BridgeDir(t, dir)
	relay, address := startE4PersonalRelay(t, filepath.Join(root, "agent.sock"))
	t.Cleanup(relay.close)
	// Bind the inventory to the final management endpoint from the start.
	// Changing the target after observation must invalidate its evidence.
	f.exec("UPDATE nodes SET address=$1 WHERE id=$2", address, fixture.node)
	f.exec("UPDATE hosts SET address_override='127.0.0.1' WHERE binding_id=$1", fixture.bindingA)
}

func startE4DeliveryBridge(t *testing.T, f productAccessOperator, fixture productAccessFixture, dir string) app.PersonalSourceAgent {
	t.Helper()
	root := validateE4BridgeDir(t, dir)
	pki := greR2NewPKI(t)
	for _, name := range []string{"ca.crt", "server.crt", "server.key", "client.crt", "binding.id", "node.id", "setup", "ready", "client.uri", "connected", "isolated", "isolated.checked", "recovered", "recovered.checked", "revoked", "done", "profile.tmp"} {
		if _, err := os.Lstat(filepath.Join(root, name)); err == nil {
			t.Fatalf("bridge directory contains stale %s marker/material", name)
		} else if !os.IsNotExist(err) {
			t.Fatalf("inspect bridge path %s", name)
		}
	}
	writeE4BridgeFile(t, filepath.Join(root, "ca.crt"), pki.ca.certPEM)
	writeE4BridgeFile(t, filepath.Join(root, "server.crt"), pki.agent.certPEM)
	writeE4BridgeFile(t, filepath.Join(root, "server.key"), pki.agent.keyPEM)
	writeE4BridgeFile(t, filepath.Join(root, "client.crt"), pki.panel.certPEM)
	writeE4BridgeFile(t, filepath.Join(root, "binding.id"), fixture.bindingA.String())
	writeE4BridgeFile(t, filepath.Join(root, "node.id"), fixture.node.String())

	if _, err := f.pool.Exec(f.ctx, `INSERT INTO keygen_ca(id,cert_pem,private_key_pem,panel_client_cert_pem,panel_client_key_pem)
		VALUES(1,$1,'bridge',$2,$3)`, pki.ca.certPEM, pki.panel.certPEM, pki.panel.keyPEM); err != nil {
		t.Fatal("seed bridge mTLS authority")
	}
	t.Cleanup(func() {
		_, _ = f.pool.Exec(context.Background(), "DELETE FROM keygen_ca WHERE id=1 AND cert_pem=$1", pki.ca.certPEM)
	})
	writeE4BridgeMarker(t, filepath.Join(root, "setup"))
	waitE4BridgeMarker(t, filepath.Join(root, "ready"))

	transport := fleet.NewUserTransport(fleet.NewNodes(f.pool))
	t.Cleanup(transport.CloseIdleConnections)
	return transport
}

func runE4PersonalMTLSBridge(t *testing.T, f productAccessOperator, fixture productAccessFixture, assignmentID uuid.UUID, tokenA, dir string) {
	root := validateE4BridgeDir(t, dir)
	transport := startE4DeliveryBridge(t, f, fixture, root)
	if err := app.ReconcilePersonalSources(f.ctx, f.pool, transport); err != nil {
		t.Fatalf("production mTLS personal-source reconcile: %v", err)
	}
	raw := awaitRawSubscription(t, f, tokenA, func(raw string) bool {
		return rawHasVLESSPort(raw, "443") && rawHasVLESSPort(raw, "444")
	})
	uri := assertPublicRawVLESSBody(t, raw, fixture.userA, fixture.bindingA)
	writeE4BridgeFile(t, filepath.Join(root, "client.uri"), uri)
	waitE4BridgeMarker(t, filepath.Join(root, "connected"))
	status, body := f.request(t, true, http.MethodGet, "/api/users/"+fixture.userB.String()+"/endpoints", nil, f.origin)
	if status != http.StatusOK || !endpointContainsPort(body, fixture.portB) || endpointContainsPort(body, fixture.portA) {
		t.Fatal("bridge user B response was not exactly 200 with port 444 only")
	}

	status, body = f.request(t, true, http.MethodPut, "/api/product-access/assignments/"+assignmentID.String()+"/personal-source", map[string]any{
		"action": "revoke", "expectedVersion": 2,
	}, f.origin)
	if status != http.StatusOK || mapString(body, "status") != "queued" {
		t.Fatalf("bridge revoke: HTTP %d (%s)", status, responseError(body))
	}
	if err := app.ReconcilePersonalSources(f.ctx, f.pool, transport); err != nil {
		t.Fatalf("production mTLS personal-source removal: %v", err)
	}
	_ = awaitRawSubscription(t, f, tokenA, func(raw string) bool {
		return !rawHasVLESSPort(raw, "443") && rawHasVLESSPort(raw, "444")
	})
	writeE4BridgeMarker(t, filepath.Join(root, "revoked"))
	waitE4BridgeMarker(t, filepath.Join(root, "done"))
}

type e4PersonalRelay struct {
	ln      net.Listener
	socket  string
	stop    chan struct{}
	mu      sync.Mutex
	offline bool
	active  map[net.Conn]struct{}
	refused int
}

// The outage fixture cuts both existing streams and new connections. The
// packet probe stays on independent veth links in the other namespace.
func (r *e4PersonalRelay) setOffline(offline bool) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.offline = offline
	if offline {
		for c := range r.active {
			_ = c.Close()
		}
	}
	return r.refused
}

func (r *e4PersonalRelay) serve(client net.Conn) {
	r.mu.Lock()
	if r.offline {
		r.refused++
		r.mu.Unlock()
		_ = client.Close()
		return
	}
	r.active[client] = struct{}{}
	r.mu.Unlock()
	defer func() { r.mu.Lock(); delete(r.active, client); r.mu.Unlock() }()
	proxyE4PersonalRelay(client, r.socket)
}

func (r *e4PersonalRelay) close() {
	select {
	case <-r.stop:
		return
	default:
		close(r.stop)
		_ = r.ln.Close()
	}
}

func startE4PersonalRelay(t *testing.T, socket string) (*e4PersonalRelay, string) {
	t.Helper()
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal("start personal-source TCP relay")
	}
	r := &e4PersonalRelay{ln: ln, socket: socket, stop: make(chan struct{}), active: make(map[net.Conn]struct{})}
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				select {
				case <-r.stop:
					return
				default:
				}
				continue
			}
			go r.serve(conn)
		}
	}()
	return r, ln.Addr().String()
}

func proxyE4PersonalRelay(client net.Conn, socket string) {
	defer client.Close()
	server, err := net.DialTimeout("unix", socket, 5*time.Second)
	if err != nil {
		return
	}
	defer server.Close()
	done := make(chan struct{}, 2)
	go func() { _, _ = io.Copy(server, client); done <- struct{}{} }()
	go func() { _, _ = io.Copy(client, server); done <- struct{}{} }()
	<-done
}

func validateE4BridgeDir(t *testing.T, raw string) string {
	t.Helper()
	if !filepath.IsAbs(raw) {
		t.Fatal("ICESLAB_E4_BRIDGE_DIR must be absolute")
	}
	info, err := os.Lstat(raw)
	if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 || info.Mode().Perm()&0o077 != 0 {
		t.Fatal("bridge directory must be a private, non-symlink 0700 directory")
	}
	return filepath.Clean(raw)
}

func writeE4BridgeFile(t *testing.T, path, value string) {
	t.Helper()
	if strings.Contains(value, "\n") && filepath.Base(path) != "server.crt" && filepath.Base(path) != "server.key" && filepath.Base(path) != "client.crt" && filepath.Base(path) != "ca.crt" {
		t.Fatal("bridge identity/material file contains a newline")
	}
	if err := os.WriteFile(path, []byte(value), 0o600); err != nil {
		t.Fatal("write bridge material")
	}
	if err := os.Chmod(path, 0o600); err != nil {
		t.Fatal("chmod bridge material")
	}
}

func writeE4BridgeMarker(t *testing.T, path string) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		t.Fatal("write bridge marker")
	}
	if err := f.Close(); err != nil {
		t.Fatal("close bridge marker")
	}
}

func waitE4BridgeMarker(t *testing.T, path string) {
	t.Helper()
	waitE4BridgeMarkerEvery(t, path, 100*time.Millisecond)
}

func waitE4BridgeMarkerEvery(t *testing.T, path string, interval time.Duration) {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		info, err := os.Lstat(path)
		if err == nil {
			if info.Mode().IsRegular() && info.Mode()&os.ModeSymlink == 0 && info.Mode().Perm() == 0o600 {
				return
			}
			t.Fatal("bridge marker has unsafe type or mode")
		}
		if !os.IsNotExist(err) {
			t.Fatal("inspect bridge marker")
		}
		time.Sleep(interval)
	}
	t.Fatalf("timed out waiting for bridge marker %s", filepath.Base(path))
}
