package awgports

import (
	"encoding/hex"
	"encoding/json"
	"io"
	"net/netip"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/google/uuid"
)

// The simulated GRE inventory supplies the interface indices. Every
// mapping and route identity comes from the panel's committed dispatch.
func panelObservation(t *testing.T, ns uint64, index func(string) int) (dnatScope, ExitObservation) {
	t.Helper()
	dir, proto := os.Getenv("ICESLAB_E4_PORT_BRIDGE"), os.Getenv("ICESLAB_DNAT_PROTO")
	if proto != "tcp" && proto != "udp" && proto != "race" {
		t.Fatal("test protocol")
	}
	file, e := os.OpenFile(filepath.Join(dir, proto+".plan"), os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if e != nil {
		t.Fatal("port dispatch")
	}
	defer file.Close()
	st, e := file.Stat()
	if e != nil || st.Mode() != 0600 || st.Size() <= 0 || st.Size() > 8192 || st.Sys().(*syscall.Stat_t).Uid != uint32(os.Geteuid()) || st.Sys().(*syscall.Stat_t).Nlink != 1 {
		t.Fatal("unsafe dispatch")
	}
	var p struct {
		Installation, Generation uuid.UUID
		RouteDigest              string
		Request                  struct {
			ID, DeviceID, AttemptID uuid.UUID
			RouteRevision           uint64
			Transport               string
			First, Last, PeerFirst  uint16
		}
		Proof struct {
			ExitNodeID, LeaseID, LinkID uuid.UUID
			LeaseVersion                int64
			LocalIP, PeerIP             netip.Addr
			RouteDeadline               time.Time
		}
	}
	data, e := io.ReadAll(io.LimitReader(file, 8193))
	if e != nil || int64(len(data)) != st.Size() || json.Unmarshal(data, &p) != nil {
		t.Fatal("dispatch decode")
	}
	if proto == "race" {
		proto = "udp"
	}
	r, b := p.Request, p.Proof
	plan, e := hex.DecodeString(p.RouteDigest)
	expectedFirst := uint16(31011)
	if os.Getenv("ICESLAB_E4_PORT_ROUTER") == "1" {
		expectedFirst = 24011
	}
	if e != nil || len(plan) != 32 || [32]byte(plan) == [32]byte{} || r.Transport != proto || r.First != 24011 || r.Last != 24012 || r.PeerFirst != expectedFirst || b.LocalIP.String() != "10.77.0.11" || b.PeerIP.String() != "10.66.66.2" {
		t.Fatal("dispatch topology mismatch")
	}
	ref := ReservationRef{ID: r.ID, Version: 2}
	boot, e := dnatBoot()
	s := dnatScope{Installation: p.Installation, Node: b.ExitNodeID, Generation: p.Generation, Boot: boot, Namespace: ns, Reservations: []ReservationRef{ref}}
	if e != nil || !s.valid() {
		t.Fatal("invalid exit authority")
	}
	// Never extend the authority beyond its route deadline.
	observation := ExitObservation{
		Reservation: Reservation{Ref: ref, DeviceID: r.DeviceID, LeaseID: b.LeaseID, LeaseVersion: b.LeaseVersion, LeaseUntil: b.RouteDeadline, LocalIP: b.LocalIP, PeerIP: b.PeerIP, Transport: proto, First: r.First, Last: r.Last, PeerFirst: r.PeerFirst},
		Namespace:   ns, NodeID: s.Node, Generation: s.Generation, LinkID: b.LinkID, AttemptID: r.AttemptID, RouteRevision: r.RouteRevision, PlanDigest: [32]byte(plan), RouteUntil: b.RouteDeadline,
		TableHandle: 4, TunnelIndex: index("rsa0"), Uplink: index("br0"), UplinkName: "br0", PeerSelector: netip.PrefixFrom(b.PeerIP, 32), SNAT: b.LocalIP,
	}
	return s, observation
}

// This private mailbox passes only the pre-activation intent. The panel
// cannot receive a cleanup result or authorization to release through it.
func awaitPanelPin(t *testing.T, digest [32]byte) bool {
	dir, proto := os.Getenv("ICESLAB_E4_PORT_BRIDGE"), os.Getenv("ICESLAB_DNAT_PROTO")
	write := func(ext string, data []byte) {
		f, e := os.OpenFile(filepath.Join(dir, proto+ext), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if e != nil {
			t.Fatal("create controller record")
		}
		n, e := f.Write(data)
		if f.Close() != nil || e != nil || n != len(data) {
			t.Fatal("controller record")
		}
	}
	write(".intent", digest[:])
	write(".prepared", nil)
	for end := time.Now().Add(5 * time.Second); time.Now().Before(end); {
		ext := ".pinned"
		if proto == "race" {
			ext = ".refused"
		}
		st, e := os.Lstat(filepath.Join(dir, proto+ext))
		if e == nil && st.Mode() == 0600 && st.Size() == 0 {
			return proto != "race"
		}
		if !os.IsNotExist(e) {
			t.Fatal("invalid controller confirmation")
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("missing panel confirmation")
	return false
}
