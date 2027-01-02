package xray

import (
	"context"
	"io"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/icecompany-tech/iceslab/apps/node/internal/core"
	"github.com/icecompany-tech/iceslab/apps/node/internal/dto"
)

func TestLiveOperatorObservations(t *testing.T) {
	bin := os.Getenv("XRAY_BIN")
	if bin == "" {
		t.Skip("XRAY_BIN not set")
	}
	ctx := context.Background()
	port, api := freePort(t), freePort(t)
	adapter := New(Config{BinaryPath: bin, ConfigPath: filepath.Join(t.TempDir(), "xray.json"), Inbound: InboundConfig{ApiPort: api, ListenHost: "127.0.0.1"}}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	t.Cleanup(func() { _ = adapter.Stop(ctx) })
	const userID = "11111111-1111-4111-8111-111111111111"
	const secret = "22222222-2222-4222-8222-222222222222"
	if err := adapter.AddUser(core.User{UserID: userID, Username: "observer", XrayUUID: secret}); err != nil {
		t.Fatal(err)
	}
	const otherID = "44444444-4444-4444-8444-444444444444"
	if err := adapter.AddUser(core.User{UserID: otherID, Username: "unaffected", XrayUUID: "55555555-5555-4555-8555-555555555555"}); err != nil {
		t.Fatal(err)
	}
	if err := adapter.ApplyInbound(port, []byte(`{"inboundId":"33333333-3333-4333-8333-333333333333","subprotocol":"socks","security":"none","network":"raw"}`)); err != nil {
		t.Fatal(err)
	}
	echo, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer echo.Close()
	go func() {
		for {
			c, err := echo.Accept()
			if err != nil {
				return
			}
			go func() { _, _ = io.Copy(c, c); _ = c.Close() }()
		}
	}()
	dial := func(octet byte) net.Conn {
		t.Helper()
		from := &net.TCPAddr{IP: net.IPv4(127, 0, 0, octet)}
		for end := time.Now().Add(8 * time.Second); time.Now().Before(end); time.Sleep(100 * time.Millisecond) {
			conn, err := socksDialFrom(from, port, "observer", secret, echo.Addr().String())
			if err == nil {
				return conn
			}
		}
		t.Fatal("local client could not connect")
		return nil
	}
	ordinary := dial(2)
	defer ordinary.Close()
	_ = ordinary.SetDeadline(time.Now().Add(4 * time.Second))
	if _, err := ordinary.Write([]byte("ping")); err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 4)
	if _, err := io.ReadFull(ordinary, buf); err != nil || string(buf) != "ping" {
		t.Fatal("ordinary stream failed before the observation")
	}
	observed, err := adapter.LiveSessions(ctx)
	if err != nil || !observed.Complete || len(observed.Rows) != 1 || observed.Rows[0].Address != "127.0.0.2" || observed.Rows[0].Removed {
		t.Fatalf("unexpected session snapshot, %d rows, error=%v", len(observed.Rows), err)
	}
	if !adapter.TorrentObservations(true).Reporting {
		t.Fatal("local rule reporter unavailable")
	}
	attempt := dial(3)
	handshake := append([]byte{19}, []byte("BitTorrent protocol")...)
	handshake = append(handshake, make([]byte, 48)...)
	if _, err := attempt.Write(handshake); err != nil {
		t.Fatal(err)
	}
	defer attempt.Close()
	for end := time.Now().Add(5 * time.Second); ; time.Sleep(100 * time.Millisecond) {
		b := adapter.TorrentObservations(true)
		if len(b.Samples) == 1 && b.Samples[0].UserID == userID && b.Samples[0].Count == 1 {
			break
		}
		if time.Now().After(end) {
			t.Fatal("native BitTorrent reject did not reach the private recorder")
		}
	}
	req := dto.RestartSessions{Ticket: observed.Ticket, Scope: "all-xray-connections", Engine: "xray", Email: "observer", Address: "127.0.0.9"}
	if ok, err := adapter.RestartSessions(ctx, req); err != nil || ok {
		t.Fatal("inactive address permitted")
	}
	req.Address = "127.0.0.2"
	if ok, err := adapter.RestartSessions(ctx, req); err != nil || !ok {
		t.Fatalf("restart refused: %v", err)
	}
	if ok, _ := adapter.RestartSessions(ctx, req); ok {
		t.Fatal("replay restarted the core")
	}
	if _, err := ordinary.Read(buf); err == nil {
		t.Fatal("old stream survived")
	}
	next, err := adapter.LiveSessions(ctx)
	if err != nil || len(next.Rows) != 0 {
		t.Fatal("new core still shows the old address")
	}
	if err := adapter.RemoveUser(userID); err != nil {
		t.Fatal(err)
	}
	// A positive control on the same listener distinguishes access denial from downtime.
	var control net.Conn
	for end := time.Now().Add(5 * time.Second); time.Now().Before(end); time.Sleep(100 * time.Millisecond) {
		control, err = socksDialFrom(nil, port, "unaffected", "55555555-5555-4555-8555-555555555555", echo.Addr().String())
		if err == nil {
			break
		}
	}
	if err != nil {
		t.Fatal("unaffected credentials could not connect after removal")
	}
	defer control.Close()
	denied, err := socksDialFrom(nil, port, "observer", secret, echo.Addr().String())
	if err == nil {
		denied.Close()
		t.Fatal("a new connection accepted the removed credentials")
	}
}

func TestTorrentIdentitiesRespectTheAcceptedInbound(t *testing.T) {
	const other = "11111111-1111-4111-8111-111111111111"
	a := Adapter{
		users: map[string]xrayClient{
			other:   {Email: other, Login: "ordinary"},
			"owner": {Email: "owner", Login: other, Inbounds: "plain"},
		},
		torrentInbounds: map[string]InboundConfig{
			"plain": {ID: "plain", Subprotocol: "socks"}, "uuid": {ID: "uuid", Subprotocol: "vless"},
		},
	}
	if a.observedUserLocked("plain", other) != "owner" || a.observedUserLocked("uuid", other) != other ||
		a.observedUserLocked("link", other) != "" || a.observedUserLocked("uuid", "owner") != "" {
		t.Fatal("misattributed observation")
	}
	a.users["duplicate"] = xrayClient{Email: "duplicate", Login: other}
	if a.observedUserLocked("plain", other) != "" {
		t.Fatal("an ambiguous login was attributed")
	}
}
