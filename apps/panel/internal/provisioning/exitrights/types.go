// Package exitrights evaluates address inventory, authorizes exit assignments
// and persists private leases in PostgreSQL. HTTP and agent transport are
// outside this package.
package exitrights

import (
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	wire "github.com/icecompany-tech/iceslab/packages/contract"
)

// The wire contract is owned by packages/contract. These aliases deliberately
// keep the domain package from growing a second JSON contract.
type AddressSnapshot = wire.AddressSnapshot
type AddressObservation = wire.AddressObservation
type AddressProbe = wire.AddressProbe
type AddressRoute = wire.AddressRoute

type AddressKind = string

const (
	AddressKindHost      = "host"
	AddressKindInternal  = "internal"
	AddressKindTunnel    = "tunnel"
	AddressKindContainer = "container"
	AddressKindUnknown   = "unknown"
)

type ProbeStatus = string

const (
	ProbeOK          = "ok"
	ProbeUnavailable = "unavailable"
)

type AddressState string

const (
	AddressConfirmed  AddressState = "confirmed"
	AddressUnverified AddressState = "unverified"
	AddressConflict   AddressState = "conflict"
	AddressExcluded   AddressState = "excluded"
)

type InventoryStatus string

const (
	InventoryReady       InventoryStatus = "ready"
	InventoryStale       InventoryStatus = "stale"
	InventoryUnsupported InventoryStatus = "unsupported"
	InventoryUnknown     InventoryStatus = "unknown"
)

var (
	ErrInvalidSnapshot   = errors.New("invalid address snapshot")
	ErrNoAccess          = errors.New("no permitted exit")
	ErrCapacity          = errors.New("exit capacity exhausted")
	ErrConflict          = errors.New("exit resource conflict")
	ErrUnconfirmed       = errors.New("exit address is not confirmed")
	ErrUnavailable       = errors.New("exit address is unavailable")
	ErrInvalidRequest    = errors.New("invalid exit assignment request")
	ErrLeaseConflict     = errors.New("lease operation conflicts with an existing lease")
	ErrLeaseStale        = errors.New("lease version or operation key is stale")
	ErrLeaseState        = errors.New("lease is not in the required state")
	ErrIPMismatch        = errors.New("lease external IP does not match the reserved IP")
	ErrCleanupIncomplete = errors.New("lease cleanup is incomplete")
	ErrExpired           = errors.New("lease has expired")
	ErrDurableScope      = errors.New("durable lease scope is not supported yet")
)

// StableAddressID derives identity from node, interface and local address;
// changes in observed public IP therefore do not create a new resource.
func StableAddressID(nodeID uuid.UUID, iface, localIP string) uuid.UUID {
	if address, err := netip.ParseAddr(localIP); err == nil {
		localIP = address.String()
	}
	return uuid.NewSHA1(nodeID, []byte(iface+"\x00"+localIP))
}

// kernelInterfaceName reverses the agent's interfaceLabel exactly once.
// The ID uses raw kernel bytes, including non-UTF-8 names. The diagnostic
// label stays escaped in the assessment. Reject aliases of ordinary names.
func kernelInterfaceName(label string) (string, bool) {
	const prefix = "ifname:"
	if label == "" || len(label) > 64 {
		return "", false
	}
	name := label
	if encoded, escaped := strings.CutPrefix(label, prefix); escaped {
		decoded, err := hex.DecodeString(encoded)
		if err != nil || len(decoded) == 0 || hex.EncodeToString(decoded) != encoded {
			return "", false
		}
		name = string(decoded)
	}
	if strings.IndexByte(name, 0) >= 0 {
		return "", false
	}
	needsEscape := strings.HasPrefix(name, prefix)
	for i := 0; i < len(name); i++ {
		b := name[i]
		if b < '!' || b > '~' || b == '/' || b == '\\' {
			needsEscape = true
			break
		}
	}
	return name, needsEscape == strings.HasPrefix(label, prefix)
}

func validateSnapshot(s AddressSnapshot) (time.Time, error) {
	if s.Schema != 1 || s.NodeID == "" || s.Generation == "" || s.ObservedAt == "" {
		return time.Time{}, fmt.Errorf("%w: schema, identity or observedAt", ErrInvalidSnapshot)
	}
	nodeID, err := uuid.Parse(s.NodeID)
	if err != nil || nodeID == uuid.Nil || nodeID.String() != s.NodeID {
		return time.Time{}, fmt.Errorf("%w: nodeId", ErrInvalidSnapshot)
	}
	if generation, err := uuid.Parse(s.Generation); err != nil || generation == uuid.Nil || generation.String() != s.Generation {
		return time.Time{}, fmt.Errorf("%w: generation", ErrInvalidSnapshot)
	}
	observedAt, err := time.Parse(time.RFC3339, s.ObservedAt)
	if err != nil || !strings.HasSuffix(s.ObservedAt, "Z") || observedAt.Location() != time.UTC {
		return time.Time{}, fmt.Errorf("%w: observedAt must be UTC RFC3339", ErrInvalidSnapshot)
	}
	revision, err := strconv.ParseUint(s.Revision, 10, 64)
	if err != nil || revision == 0 || s.Revision != strconv.FormatUint(revision, 10) {
		return time.Time{}, fmt.Errorf("%w: revision must be a canonical positive decimal", ErrInvalidSnapshot)
	}
	seen := make(map[string]struct{}, len(s.Addresses))
	for i, address := range s.Addresses {
		name, ok := kernelInterfaceName(address.Interface)
		ip, err := netip.ParseAddr(address.LocalIP)
		if !ok || err != nil || ip.Is4In6() || ip.Zone() != "" || ip.String() != address.LocalIP ||
			address.PrefixLength < 0 || address.PrefixLength > ip.BitLen() {
			return time.Time{}, fmt.Errorf("%w: invalid address %d", ErrInvalidSnapshot, i)
		}
		if address.ID != StableAddressID(nodeID, name, address.LocalIP).String() {
			return time.Time{}, fmt.Errorf("%w: address %d has unstable id", ErrInvalidSnapshot, i)
		}
		if _, ok := seen[address.ID]; ok {
			return time.Time{}, fmt.Errorf("%w: duplicate address %s", ErrInvalidSnapshot, address.ID)
		}
		seen[address.ID] = struct{}{}
		switch address.Kind {
		case AddressKindHost, AddressKindInternal, AddressKindTunnel, AddressKindContainer, AddressKindUnknown:
		default:
			return time.Time{}, fmt.Errorf("%w: invalid address kind %q", ErrInvalidSnapshot, address.Kind)
		}
		seenObservers := make(map[string]struct{}, len(address.Observations))
		for _, probe := range address.Observations {
			if !probe.Valid() {
				return time.Time{}, fmt.Errorf("%w: invalid observation", ErrInvalidSnapshot)
			}
			observer := strings.ToLower(probe.Observer)
			if _, ok := seenObservers[observer]; ok {
				return time.Time{}, fmt.Errorf("%w: duplicate observer", ErrInvalidSnapshot)
			}
			seenObservers[observer] = struct{}{}
		}
	}
	for i, route := range s.Routes {
		if _, ok := kernelInterfaceName(route.Interface); !ok || route.Table == "" {
			return time.Time{}, fmt.Errorf("%w: invalid route %d", ErrInvalidSnapshot, i)
		}
		if _, _, err := net.ParseCIDR(route.Destination); err != nil {
			return time.Time{}, fmt.Errorf("%w: route %d has invalid destination", ErrInvalidSnapshot, i)
		}
		if route.Gateway != "" && net.ParseIP(route.Gateway) == nil {
			return time.Time{}, fmt.Errorf("%w: route %d has invalid gateway", ErrInvalidSnapshot, i)
		}
	}
	return observedAt, nil
}

type AddressAssessment struct {
	ID         string       `json:"id"`
	Interface  string       `json:"interface"`
	LocalIP    string       `json:"localIp"`
	PublicIP   string       `json:"publicIp"`
	ExpectedIP string       `json:"expectedIp"`
	State      AddressState `json:"state"`
	Reason     string       `json:"reason"`
}
