package contract

import (
	"encoding/binary"
	"errors"
	"github.com/google/uuid"

	catalog "github.com/icecompany-tech/iceslab/apps/panel/internal/catalog/contract"
	"net/netip"
	"strconv"
	"strings"
)

// AWGPeerState reports whether a permitted profile can hand out an address.
type AWGPeerState string

const (
	AWGPeerReady         AWGPeerState = "ready"
	AWGPeerExhausted     AWGPeerState = "exhausted"
	AWGPeerOutsideSubnet AWGPeerState = "outside-subnet"
	AWGPeerUnavailable   AWGPeerState = "unavailable"
)

type AWGPeerAllocation struct {
	State AWGPeerState
	// IP is set only when the current profile can serve the recorded peer.
	IP string
}

// ErrAWGPeerContention calls for retrying after concurrent allocators
// repeatedly won the next address. Exhaustion is a separate profile result.
var ErrAWGPeerContention = errors.New("AWG peer pool changed during allocation")

type awgPeerRange struct {
	first, last netip.Addr
}

// awgSubnet uses the decimal IPv4 form the profile schema accepts, including
// legacy leading zeroes and CIDRs that name a host within their network.
func awgSubnet(cidr string) (awgPeerRange, bool) {
	address, prefixText, hasSlash := strings.Cut(cidr, "/")
	prefix, err := strconv.ParseUint(prefixText, 10, 8)
	if !hasSlash || len(prefixText) > 2 || err != nil || prefix < 8 || prefix > 30 {
		return awgPeerRange{}, false
	}
	octets := strings.Split(address, ".")
	if len(octets) != 4 {
		return awgPeerRange{}, false
	}
	var buf [4]byte
	for i, octet := range octets {
		n, err := strconv.ParseUint(octet, 10, 8)
		if len(octet) > 3 || err != nil {
			return awgPeerRange{}, false
		}
		buf[i] = byte(n)
	}
	hostMask := uint32(1)<<(32-prefix) - 1
	base := binary.BigEndian.Uint32(buf[:]) &^ hostMask
	encode := func(address uint32) netip.Addr {
		var ip [4]byte
		binary.BigEndian.PutUint32(ip[:], address)
		return netip.AddrFrom4(ip)
	}
	// Reserve the subnet's network, gateway and broadcast.
	return awgPeerRange{first: encode(base + 2), last: encode((base | hostMask) - 1)}, true
}

func (pool awgPeerRange) existing(ip string) AWGPeerAllocation {
	addr, err := netip.ParseAddr(ip)
	if err != nil || !addr.Is4() || addr.Compare(pool.first) < 0 || addr.Compare(pool.last) > 0 {
		return AWGPeerAllocation{State: AWGPeerOutsideSubnet}
	}
	return AWGPeerAllocation{State: AWGPeerReady, IP: ip}
}

// requestedAWGPools canonicalizes repeated requests. Conflicting subnets for
// the same profile cannot pick an arbitrary winner.
func requestedAWGPools(requests []AWGPeerRequest) map[uuid.UUID]awgPeerRange {
	pools := make(map[uuid.UUID]awgPeerRange, len(requests))
	for _, req := range requests {
		subnet := req.Subnet
		if subnet == "" {
			subnet = catalog.DefaultAWGSubnet
		}
		pool, valid := awgSubnet(subnet)
		prev, repeated := pools[req.ProfileID]
		if !valid || (repeated && prev != pool) {
			pool = awgPeerRange{}
		}
		pools[req.ProfileID] = pool
	}
	return pools
}
