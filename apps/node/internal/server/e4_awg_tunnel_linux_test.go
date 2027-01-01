//go:build linux

package server

import (
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"time"
)

// The test adapter renders real configs but has no kernel CLI. Hold its
// HTTP receipt until the private userspace engine accepts the actual file
// and the runner reads back the peer set. Never print config or key data.
func liveTunnelReceipt(next http.Handler, path, socket string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != awgDeviceLeasePath {
			next.ServeHTTP(w, r)
			return
		}
		rec := httptest.NewRecorder()
		next.ServeHTTP(rec, r)
		if rec.Code == http.StatusOK && !applyTunnelConfig(path, socket) {
			w.WriteHeader(http.StatusConflict)
			return
		}
		for name, values := range rec.Header() {
			w.Header()[name] = values
		}
		w.WriteHeader(rec.Code)
		_, _ = w.Write(rec.Body.Bytes())
	})
}

func applyTunnelConfig(path, socket string) bool {
	data, err := os.ReadFile(path)
	if err != nil || len(data) == 0 || len(data) > 16384 {
		return false
	}
	peer, err := net.DialTimeout("unix", socket, time.Second)
	if err != nil {
		return false
	}
	defer peer.Close()
	stream, ok := peer.(*net.UnixConn)
	if !ok || peer.SetDeadline(time.Now().Add(2*time.Second)) != nil {
		return false
	}
	n, err := peer.Write(data)
	if err != nil || n != len(data) || stream.CloseWrite() != nil {
		return false
	}
	reply, err := io.ReadAll(io.LimitReader(peer, 4))
	return err == nil && string(reply) == "OK\n"
}
