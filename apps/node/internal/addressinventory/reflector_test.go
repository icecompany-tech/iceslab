package addressinventory

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"
)

func TestReflectorUsesBoundSourceAndFixedFamilyWithoutRedirect(t *testing.T) {
	a := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/redirect" {
			http.Redirect(w, r, "https://different.invalid/", http.StatusFound)
			return
		}
		_, _ = w.Write([]byte("192.0.2.20\n"))
	}))
	defer a.Close()
	port := strings.TrimPrefix(a.URL, "https://127.0.0.1:")
	pair, err := parseReflectors(`[{"id":"a","url":"https://127.0.0.1:` + port + `/ip"},{"id":"b","url":"https://b.example/ip","ipv4":"127.0.0.2"}]`)
	if err != nil {
		t.Fatal(err)
	}
	roots := x509.NewCertPool()
	roots.AddCert(a.Certificate())
	cfg := &tls.Config{MinVersion: tls.VersionTLS12, RootCAs: roots}
	source := sourceAddress{interfaceName: "eth2", prefix: netip.MustParsePrefix("10.0.0.8/24")}
	calls := 0
	dial := func(ctx context.Context, got sourceAddress, dst netip.AddrPort) (net.Conn, error) {
		calls++
		if got != source || dst.String() != "127.0.0.1:"+port {
			return nil, errors.New("unexpected binding")
		}
		return (&net.Dialer{}).DialContext(ctx, "tcp4", dst.String())
	}
	if ip, err := measure(t.Context(), pair[0], source, dial, cfg); err != nil || ip.String() != "192.0.2.20" {
		t.Fatalf("bound HTTPS measurement: %v, %v", ip, err)
	}
	other := pair[0]
	other.URL = a.URL + "/redirect"
	if _, err := measure(t.Context(), other, source, dial, cfg); err == nil || calls != 2 {
		t.Fatalf("redirect accepted or followed: calls=%d, err=%v", calls, err)
	}
	other = pair[0]
	other.URL = "https://wrong.example:" + port + "/ip"
	if _, err := measure(t.Context(), other, source, dial, cfg); err == nil || calls != 3 {
		t.Fatalf("wrong TLS identity accepted: calls=%d, err=%v", calls, err)
	}
}
