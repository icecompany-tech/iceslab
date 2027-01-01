package parity_test

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	panelapp "github.com/icecompany-tech/iceslab/apps/panel/internal/app"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/awgports"
)

// A second certificate valid for the same IP and CA must be rejected
// during TLS. Count the actual handshakes, not just client-side errors.
func foreignPortExit(t *testing.T, pki greR2PKI) string {
	t.Helper()
	pair, err := tls.X509KeyPair([]byte(pki.agent.certPEM), []byte(pki.agent.keyPEM))
	if err != nil {
		t.Fatal("foreign leaf")
	}
	roots := x509.NewCertPool()
	roots.AddCert(pki.ca.cert)
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal("foreign listener")
	}
	config := &tls.Config{Certificates: []tls.Certificate{pair}, ClientCAs: roots, ClientAuth: tls.RequireAndVerifyClientCert, MinVersion: tls.VersionTLS12}
	done := make(chan int, 1)
	go func() {
		n := 0
		defer func() { done <- n }()
		for n < 2 {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			_ = conn.SetDeadline(time.Now().Add(3 * time.Second))
			err = tls.Server(conn, config).Handshake()
			_ = conn.Close()
			if err == nil || !strings.Contains(err.Error(), "remote error: tls:") {
				return
			}
			n++
		}
	}()
	t.Cleanup(func() {
		_ = ln.Close()
		select {
		case n := <-done:
			if n != 2 {
				t.Error("expected two TLS pin rejections")
			}
		case <-time.After(4 * time.Second):
			t.Error("foreign TLS peer did not stop")
		}
	})
	return ln.Addr().String()
}

// The exit's local observation is synthetic. The panel never receives an
// ACK via the bridge. Both HTTP implementations run in separate processes.
func checkPortCleanupExchange(t *testing.T, f productAccessOperator, p awgports.Publication, ack awgports.CleanupReceipt, check func(string, int64, int), next string, payload map[string]any, pinned bool, foreign string) {
	root := os.Getenv("ICESLAB_E4_AWG_BRIDGE_DIR")
	relay, address := startE4PersonalRelay(t, filepath.Join(root, "port.sock"))
	defer relay.close()
	var old string
	if f.pool.QueryRow(f.ctx, "SELECT address FROM nodes WHERE id=$1", ack.Exit).Scan(&old) != nil {
		t.Fatal("port exit address")
	}
	defer f.exec("UPDATE nodes SET address=$1 WHERE id=$2", old, ack.Exit)
	// The other leaf is issued by the same CA for the same IP.
	f.exec("UPDATE nodes SET address=$1 WHERE id=$2", foreign, ack.Exit)
	if _, err := panelapp.ReconcileAWGPortCleanup(f.ctx, f.pool, p.Request.DeviceID, p.Request.ID, ack.Withdrawal); err == nil {
		t.Fatal("foreign exit certificate")
	}
	check("withdrawing", 3, 3)
	f.exec("UPDATE nodes SET address=$1 WHERE id=$2", address, ack.Exit)
	data, err := json.Marshal(struct {
		Publication awgports.Publication
		Result      awgports.CleanupReceipt
	}{p, ack})
	if err != nil {
		t.Fatal("prepare synthetic exit")
	}
	writeE4BridgeFile(t, filepath.Join(root, p.Installation.String()+".port"), string(data))
	f.advanceCache(time.Minute + time.Second)
	// This exit only exposes the receipt endpoint. A pinned installation
	// returns 404 to the command; an unpinned one must never receive it.
	// The exit drops one successful response and then returns those stale
	// bytes against a new challenge. No automatic retries are allowed.
	for range 2 {
		status, err := panelapp.ReconcileAWGPortWithdrawal(f.ctx, f.pool, p.Request.DeviceID, p.Request.ID, ack.Withdrawal)
		if err == nil || status != (awgports.Status{}) {
			t.Fatal("uncertain port receipt accepted")
		}
		check("withdrawing", 3, 3)
		var anchors, receipts int
		if f.pool.QueryRow(f.ctx, "SELECT (SELECT count(*) FROM panel.awg_port_anchors WHERE installation_id=$1),(SELECT count(*) FROM panel.awg_port_cleanup_receipts WHERE installation_id=$1)", p.Installation).Scan(&anchors, &receipts) != nil || receipts != 0 || anchors > 1 || (anchors == 1) != pinned {
			t.Fatal("failed read mutated evidence")
		}
		expectAWGPortStatus(t, f, true, http.MethodPut, next, payload, f.origin, http.StatusConflict)
	}
	// The node holds the first fresh reply until both readers have reached
	// it. Neither reader can have seen a committed result at discovery.
	status := awgports.Status{Status: "released", Version: 4}
	results := make(chan bool, 2)
	for range 2 {
		go func() {
			ctx, cancel := context.WithTimeout(f.ctx, 3*time.Second)
			defer cancel()
			got, e := panelapp.ReconcileAWGPortWithdrawal(ctx, f.pool, p.Request.DeviceID, p.Request.ID, ack.Withdrawal)
			results <- e == nil && got == status
		}()
	}
	deadline := time.NewTimer(10 * time.Second)
	defer deadline.Stop()
	successes := 0
	for range 2 {
		select {
		case ok := <-results:
			if ok {
				successes++
			}
		case <-deadline.C:
			t.Fatal("concurrent cleanup timeout")
		}
	}
	if successes != 2 {
		t.Fatal("concurrent port receipt rejected")
	}
	// A lost database commit reply must not cause another RPC.
	again, err := panelapp.ReconcileAWGPortWithdrawal(f.ctx, f.pool, p.Request.DeviceID, p.Request.ID, ack.Withdrawal)
	if err != nil || again != status {
		t.Fatal("stored receipt replay failed")
	}
	var n int
	if f.pool.QueryRow(f.ctx, "SELECT count(*) FROM panel.awg_port_cleanup_receipts WHERE installation_id=$1 AND cleanup_id=$2 AND intent=$3 AND record_sha256=$4 AND withdrawal=3", p.Installation, ack.Attempt, ack.Intent[:], ack.RecordSHA256[:]).Scan(&n) != nil || n != 1 {
		t.Fatal("missing exact port proof")
	}
}
