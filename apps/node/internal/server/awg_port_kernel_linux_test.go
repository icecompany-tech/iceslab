//go:build linux

package server

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/node/internal/awgports"
)

func requireKernelReceiptTopology(t *testing.T) {
	t.Helper()
	if os.Geteuid() != 0 {
		t.Fatal("isolated root required")
	}
	for _, name := range []string{"net", "user"} {
		st, e := os.Stat("/proc/self/ns/" + name)
		parent, err := strconv.ParseUint(os.Getenv("ICESLAB_AWGPORTS_PARENT_"+strings.ToUpper(name)), 10, 64)
		if err != nil || parent == 0 || e != nil || st.Sys().(*syscall.Stat_t).Ino == parent {
			t.Fatal("namespace")
		}
	}
	links, err := net.Interfaces()
	if err != nil || len(links) != 6 {
		t.Fatal("topology")
	}
	for _, name := range []string{"lo", "br0", "rsa0", "rsb0", "roa0", "rob0"} {
		iface, e := net.InterfaceByName(name)
		if e != nil || iface.Flags&net.FlagUp == 0 {
			t.Fatal("link")
		}
	}
}

// Run only from the disposable --handover router. No rule, journal or
// controller read by this client supplies its expected mapping.
func TestAWGPortKernelReceipt(t *testing.T) {
	if os.Getenv("ICESLAB_AWGPORTS_DNAT_SMOKE") != "1" || os.Getenv("ICESLAB_DNAT_MODE") != "handover" {
		t.Skip("isolated DNAT handover only")
	}
	stage := os.Getenv("ICESLAB_DNAT_HTTP")
	if os.Geteuid() != 0 || (stage != "pending" && stage != "forged" && stage != "confirmed") {
		t.Fatal("stage")
	}
	requireKernelReceiptTopology(t)
	bin, err := os.Executable()
	if err != nil {
		t.Fatal("lab executable")
	}
	root := filepath.Dir(bin)
	parse := func(s string) uuid.UUID {
		id, e := uuid.Parse(s)
		if e != nil || id == uuid.Nil {
			t.Fatal("invalid fixture")
		}
		return id
	}
	ids := strings.Split(os.Getenv("ICESLAB_DNAT_AUTHORITY"), ",")
	inputs := strings.Split(os.Getenv("ICESLAB_DNAT_INPUTS"), ",")
	if len(ids) != 5 || len(inputs) != 9 {
		t.Fatal("missing fixture")
	}
	until, err := strconv.ParseInt(inputs[8], 10, 64)
	if err != nil || until <= 0 {
		t.Fatal("invalid deadline")
	}
	installation, node, generation := parse(ids[0]), parse(ids[1]), parse(ids[2])
	pld, clientTLS := shutdownTLS(t)
	pld.NodeID = node.String()
	cfg := Config{Payload: pld, Logger: slog.New(slog.DiscardHandler)}
	t.Setenv("NODE_AWG_PORT_RECEIPT_DIR", root)
	t.Setenv("NODE_AWG_PORT_GENERATION", generation.String())
	t.Setenv("NODE_AWG_PORT_NFT_SHA256", os.Getenv("ICESLAB_DNAT_NFT_SHA256"))
	if ConfigurePortCleanup(&cfg, os.LookupEnv) != nil || cfg.AWGPortCleanup == nil {
		t.Fatal("receipt startup")
	}
	srv, err := New(cfg)
	if err != nil {
		t.Fatal("server startup")
	}
	// IP input/output are closed. Keep the TLS handshake and production
	// handler, without introducing a conntrack entry in the transit namespace.
	socket := filepath.Join(root, "receipt.sock")
	ln, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal("private listener")
	}
	serverTLS := &tls.Config{Certificates: clientTLS.Certificates, ClientCAs: clientTLS.RootCAs, ClientAuth: tls.RequireAndVerifyClientCert, MinVersion: tls.VersionTLS12}
	h := &http.Server{Handler: srv.routes(), ReadHeaderTimeout: 3 * time.Second}
	done := make(chan error, 1)
	go func() { done <- h.Serve(tls.NewListener(ln, serverTLS)) }()
	defer func() {
		if h.Close() != nil || <-done != http.ErrServerClosed {
			t.Error("listener close")
		}
	}()
	tr := &http.Transport{DisableKeepAlives: true, TLSClientConfig: clientTLS, DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", socket)
	}}
	defer tr.CloseIdleConnections()
	client := &http.Client{Transport: tr, Timeout: 4 * time.Second}
	var ticket string
	type response struct {
		raw  []byte
		resp *http.Response
		err  error
	}
	send := func(q portCleanupQuery) response {
		q.Nonce = uuid.New()
		raw, err := json.Marshal(q)
		if err != nil {
			return response{err: err}
		}
		resp, err := client.Post("https://127.0.0.1"+portCleanupPath, "application/json", bytes.NewReader(raw))
		return response{raw, resp, err}
	}
	check := func(r response, want int) {
		if r.err != nil {
			t.Fatal("transport")
		}
		raw, resp := r.raw, r.resp
		b, e := io.ReadAll(io.LimitReader(resp.Body, 1025))
		if resp.Body.Close() != nil || e != nil || len(b) > 1024 || resp.StatusCode != want || resp.Header.Get("Cache-Control") != "no-store" {
			t.Fatalf("status %d expected %d", resp.StatusCode, want)
		}
		if want == 409 {
			if len(b) != 0 {
				t.Fatal("unexpected evidence")
			}
			return
		}
		var ack portCleanupReply
		if json.Unmarshal(b, &ack) != nil || !validCleanupPin(ack.Intent) || ack.Attempt != parse(os.Getenv("ICESLAB_DNAT_ATTEMPT")) {
			t.Fatal("receipt")
		}
		intent, _ := hex.DecodeString(ack.Intent)
		record := sha256.Sum256(append(intent, ack.Attempt[:]...))
		expected, _ := json.Marshal(portCleanupReply{true, fmt.Sprintf("%x", sha256.Sum256(raw)), ack.Intent, ack.Attempt, hex.EncodeToString(record[:])})
		if !bytes.Equal(expected, b) || (ticket != "" && ticket != ack.Record) {
			t.Fatal("changed receipt")
		}
		ticket = ack.Record
	}
	request := func(q portCleanupQuery, want int) { check(send(q), want) }
	var queries [2]portCleanupQuery
	for i, proto := range []string{"tcp", "udp"} {
		j := 4 * i
		id := parse(ids[3+i])
		scope := awgports.MappingDigest(id, 2, parse(inputs[j]), parse(inputs[j+1]), 3, "198.51.100.11", "10.77.0.2", proto, 24011, 24012, 31011, parse(inputs[j+2]), parse(inputs[j+3]), 7, [32]byte{1}, until)
		queries[i] = portCleanupQuery{Installation: installation, Node: node, Generation: generation, Reservation: id, Withdrawal: 3, Scope: hex.EncodeToString(scope[:])}
	}
	for i, q := range queries {
		if stage != "confirmed" {
			request(q, 409)
			continue
		}
		wrong := q
		wrong.Generation = uuid.New()
		request(wrong, 409)
		wrong = q
		wrong.Scope = queries[1-i].Scope
		request(wrong, 409)
		request(q, 200)
	}
	if stage == "confirmed" {
		start := make(chan struct{})
		replies := make(chan response, 2)
		for _, q := range queries {
			go func() { <-start; replies <- send(q) }()
		}
		close(start)
		first, second := <-replies, <-replies
		check(first, 200)
		check(second, 200)
	}
}
