//go:build linux

package contract

import (
	"encoding/binary"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/net/dns/dnsmessage"
)

func profileAnswer(names *sync.Map, msg dnsmessage.Message) []byte {
	q := msg.Questions[0]
	host := strings.TrimSuffix(strings.ToLower(q.Name.String()), ".")
	names.Store(host, true)
	if q.Type != dnsmessage.TypeA || q.Class != dnsmessage.ClassINET || !strings.HasSuffix(host, ".test") {
		return nil
	}
	reply := dnsmessage.Message{Header: dnsmessage.Header{ID: msg.ID, Response: true, RecursionAvailable: true, RecursionDesired: msg.RecursionDesired}, Questions: msg.Questions,
		Answers: []dnsmessage.Resource{{Header: dnsmessage.ResourceHeader{Name: q.Name, Class: q.Class, Type: q.Type}, Body: &dnsmessage.AResource{A: [4]byte{127, 0, 0, 1}}}}}
	data, err := reply.Pack()
	if err != nil {
		return nil
	}
	return data
}

// The operator DNS editor accepts IP or HTTPS resolvers. Terminate DoH
// inside the isolated client namespace and give just its leaf to test Xray.
func profileDoH(t *testing.T, dir string) (json.RawMessage, func(string) bool) {
	t.Helper()
	var names sync.Map
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {

		var msg dnsmessage.Message
		raw, e := io.ReadAll(io.LimitReader(r.Body, 4097))
		if e != nil || len(raw) > 4096 || r.Method != "POST" || r.URL.Path != "/dns-query" || r.TLS == nil || msg.Unpack(raw) != nil || msg.Response || len(msg.Questions) != 1 {
			w.WriteHeader(400)
			return
		}
		data := profileAnswer(&names, msg)
		if len(data) == 0 {
			w.WriteHeader(400)
			return
		}
		w.Header().Set("Content-Type", "application/dns-message")
		_, _ = w.Write(data)
	}))
	srv.EnableHTTP2 = true
	srv.StartTLS()
	t.Cleanup(srv.Close)
	cert := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw})
	h, err := os.OpenFile(filepath.Join(dir, "resolver.crt"), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		t.Fatal("resolver certificate")
	}
	_, err = h.Write(cert)
	if h.Close() != nil || err != nil {
		t.Fatal("resolver certificate write")
	}
	return json.RawMessage(fmt.Sprintf(`{"servers":[{"address":"%s/dns-query"}],"queryStrategy":"UseIPv4","disableCache":true}`, srv.URL)), func(host string) bool { _, ok := names.Load(host); return ok }
}

// Every test hostname has a working Direct destination. Record queries
// independently of HTTP delivery so even an attempted fallback is visible.
func profileDNS(t *testing.T) (json.RawMessage, func(string) bool) {
	t.Helper()
	l, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal("profile DNS listener")
	}
	var names sync.Map
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			conn, err := l.Accept()
			if err != nil {
				return
			}
			wg.Add(1)
			go func(c net.Conn) {
				defer wg.Done()
				defer c.Close()
				_ = c.SetDeadline(time.Now().Add(4 * time.Second))
				var size [2]byte
				if _, err := io.ReadFull(c, size[:]); err != nil {
					return
				}
				n := binary.BigEndian.Uint16(size[:])
				if n < 17 || n > 4096 {
					return
				}
				buf := make([]byte, n)
				var msg dnsmessage.Message
				if _, err := io.ReadFull(c, buf); err != nil || msg.Unpack(buf) != nil || msg.Response || len(msg.Questions) != 1 {
					return
				}
				data := profileAnswer(&names, msg)
				if len(data) == 0 {
					return
				}
				binary.BigEndian.PutUint16(size[:], uint16(len(data)))
				_, _ = c.Write(append(size[:], data...))
			}(conn)
		}
	}()
	t.Cleanup(func() { _ = l.Close(); wg.Wait() })
	return json.RawMessage(fmt.Sprintf(`{"servers":[{"address":"tcp+local://%s"}],"queryStrategy":"UseIPv4","disableCache":true}`, l.Addr())), func(host string) bool { _, ok := names.Load(host); return ok }
}
