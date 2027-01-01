package server

import (
	"context"
	"crypto/sha256"
	"crypto/x509"
	"encoding/hex"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"syscall"

	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/node/internal/awgports"
	"github.com/icecompany-tech/iceslab/apps/node/internal/nativegre"
)

// portLookupDialer accepts a loopback listener or a private local relay.
// A transit-only exit can carry TLS over Unix without opening any IP path.
// Require the original socket and parent directory for each connection.
func portLookupDialer(address string) (string, func(context.Context) (net.Conn, error), error) {
	if !filepath.IsAbs(address) {
		a, e := netip.ParseAddrPort(address)
		if e != nil || a.String() != address || a.Port() == 0 || !a.Addr().IsLoopback() || a.Addr().Is4In6() || a.Addr().Zone() != "" {
			return "", nil, nativegre.ErrNativeGREUnready
		}
		return a.Addr().String(), func(ctx context.Context) (net.Conn, error) { return (&net.Dialer{}).DialContext(ctx, "tcp", address) }, nil
	}
	dir := filepath.Dir(address)
	private := func(path string, mode os.FileMode) os.FileInfo {
		info, e := os.Lstat(path)
		if e != nil || info.Mode() != mode {
			return nil
		}
		st, ok := info.Sys().(*syscall.Stat_t)
		if !ok || int(st.Uid) != os.Geteuid() || mode&os.ModeSocket != 0 && st.Nlink != 1 {
			return nil
		}
		return info
	}
	parent, file := private(dir, os.ModeDir|0700), private(address, os.ModeSocket|0600)
	unchanged := func() bool {
		real, e := filepath.EvalSymlinks(address)
		return e == nil && real == address && os.SameFile(parent, private(dir, os.ModeDir|0700)) && os.SameFile(file, private(address, os.ModeSocket|0600))
	}
	if parent == nil || file == nil || !unchanged() {
		return "", nil, nativegre.ErrNativeGREUnready
	}
	return "127.0.0.1", func(ctx context.Context) (net.Conn, error) {
		if !unchanged() {
			return nil, nativegre.ErrNativeGREUnready
		}
		conn, e := (&net.Dialer{}).DialContext(ctx, "unix", address)
		if e != nil {
			return nil, e
		}
		if !unchanged() {
			conn.Close()
			return nil, nativegre.ErrNativeGREUnready
		}
		return conn, nil
	}, nil
}

// ConfigurePanelPortInstallation takes a locally provisioned endpoint
// and a separate server pin. The installer is still available
// only to the recovered GRE controller and its local receipt authority.
func ConfigurePanelPortInstallation(cfg *Config, runtime *nativegre.RecoveredExecutor, address, pin string) error {
	lookup, e := lookupForExit(cfg, address, pin)
	if e != nil {
		return e
	}
	return ConfigurePortInstallation(cfg, runtime, lookup)
}

func lookupForExit(cfg *Config, address, pin string) (nativegre.AWGPortLookup, error) {
	name, dial, e := portLookupDialer(address)
	if e != nil || cfg == nil || cfg.Payload == nil || cfg.Certs == nil || !validCleanupPin(pin) || cfg.portLocal.node == uuid.Nil || cfg.portLocal.node.String() != cfg.Payload.NodeID || cfg.portLocal.generation == uuid.Nil {
		return nil, nativegre.ErrNativeGREUnready
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM([]byte(cfg.Payload.CACertPem)) {
		return nil, nativegre.ErrNativeGREUnready
	}
	raw, _ := hex.DecodeString(pin)
	node, generation, certs := cfg.portLocal.node, cfg.portLocal.generation, cfg.Certs

	return func(ctx context.Context, ref awgports.ReservationRef) (nativegre.AWGPortGrant, error) {
		// Use the same pair as the incoming command listener. A rotation during
		// this exchange invalidates the result, even if the peer sent a refusal.
		cert, e := certs.GetCertificate(nil)
		if e != nil || cert == nil || len(cert.Certificate) == 0 {
			return nativegre.AWGPortGrant{}, nativegre.ErrNativeGREUnready
		}
		fp := sha256.Sum256(cert.Certificate[0])
		read, e := nativegre.NewAWGPortLookup(node, generation, name, [32]byte(raw), roots, *cert, dial)
		if e != nil {
			return nativegre.AWGPortGrant{}, e
		}
		grant, e := read(ctx, ref)
		if ctx.Err() != nil || certs.Fingerprint() != hex.EncodeToString(fp[:]) {
			return nativegre.AWGPortGrant{}, nativegre.ErrNativeGREUnready
		}
		return grant, e
	}, nil
}
