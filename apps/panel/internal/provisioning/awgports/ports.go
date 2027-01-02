package awgports

import (
	"encoding/json"
	"net"
	"net/netip"
	"strconv"
	"time"

	"github.com/google/uuid"
)

// Request describes an equal-length external and peer range on one transport.
type Request struct {
	ID, DeviceID, AttemptID                                       uuid.UUID
	GrantVersion, DeviceRevision, DeliveryRevision, RouteRevision int64
	Transport                                                     string
	First, Last, PeerFirst                                        int32
}

func (r Request) Valid() bool {
	return r.ID != uuid.Nil && r.DeviceID != uuid.Nil && r.AttemptID != uuid.Nil &&
		r.GrantVersion > 0 && r.DeviceRevision > 0 && r.DeliveryRevision > 0 && r.RouteRevision > 0 &&
		(r.Transport == "tcp" || r.Transport == "udp") && r.First > 0 && r.Last >= r.First && r.Last <= 65535 &&
		r.PeerFirst > 0 && r.PeerFirst <= 65535-(r.Last-r.First)
}

func (r Request) includes(port int32) bool { return port >= r.First && port <= r.Last }

type serviceReport struct {
	ObservedAt time.Time
	Cores      []struct {
		Name          string
		ReservedPorts []servicePort
	}
	ReservedPorts []servicePort
}
type servicePort struct {
	Port      int32
	Transport string
	Owner     string
}

// The fleet health writer refreshes an unchanged report every ten minutes.
// No reported conflict is necessary but insufficient to open a listener.
func (r Request) servicesFree(address string, cores, chain []byte, expected bool, now time.Time) bool {
	_, raw, err := net.SplitHostPort(address)
	port, e := strconv.ParseUint(raw, 10, 16)
	if err != nil || e != nil || port == 0 || r.Transport == "tcp" && r.includes(int32(port)) {
		return false
	}
	var report serviceReport
	if json.Unmarshal(cores, &report) != nil || len(report.Cores) == 0 || report.ObservedAt.After(now) || now.Sub(report.ObservedAt) > 11*time.Minute {
		return false
	}
	for _, c := range report.Cores {
		if c.Name == "" || c.ReservedPorts == nil || !r.free(c.ReservedPorts) {
			return false
		}
	}
	if len(chain) == 0 || string(chain) == "null" {
		return !expected
	}
	var links serviceReport
	if json.Unmarshal(chain, &links) != nil || links.ReservedPorts == nil {
		return false
	}
	return r.free(links.ReservedPorts)
}
func (r Request) free(ports []servicePort) bool {
	for _, p := range ports {
		if p.Port < 1 || p.Port > 65535 || p.Owner == "" || p.Transport != "tcp" && p.Transport != "udp" || p.Transport == r.Transport && r.includes(p.Port) {
			return false
		}
	}
	return true
}

// Proof binds the reservation to independently resolved device and exit facts.
// No keys, client profiles or credentials are persisted.
type Proof struct {
	LinkID, PairID, OwnerID, ProfileID, BindingID, EntryNodeID, ExitNodeID, ProductID, LeaseID, AddressID uuid.UUID
	LeaseVersion, PairVersion                                                                             int64
	LocalIP, PublicIP, PeerIP                                                                             netip.Addr
	RouteDeadline                                                                                         time.Time
}
type Status struct {
	Version int64  `json:"version"`
	Status  string `json:"status" enum:"reserved,applying,active,withdrawing,released"`
}
