package contract

import (
	"encoding/base64"
	"net"
	"net/netip"

	"github.com/google/uuid"

	catalog "github.com/icecompany-tech/iceslab/apps/panel/internal/catalog/contract"
	wire "github.com/icecompany-tech/iceslab/packages/contract"
)

// Each generation installs its last enabled binding in push order. Retain all
// candidates so that a shadowed binding cannot leak into a scoped add.
type membershipAWG [2][]catalog.ServedBinding

// bindings are sorted by port on each node, including those without enabled hosts.
func servedAWG(bindings []catalog.ServedBinding) map[uuid.UUID]membershipAWG {
	out := make(map[uuid.UUID]membershipAWG)
	for _, b := range bindings {
		if b.Protocol != "amneziawg" {
			continue
		}
		gen := 0
		if b.AwgProtocol != nil && *b.AwgProtocol == 3 {
			gen = 1
		}
		pair := out[b.NodeID]
		pair[gen] = append(pair[gen], b)
		out[b.NodeID] = pair
	}
	return out
}

type membershipPeers struct {
	missing, ready []AWGPeerRequest
	complete       bool
}

// retainPrepared narrows this node's scope in place. Direct bindings and
// independently prepared AWG generations survive. Missing, shadowed or
// ambiguous allocations still require reconciliation before the job completes.
func (pair membershipAWG) retainPrepared(c *wire.ProtocolCredentials, scope map[uuid.UUID]bool, ips map[uuid.UUID]string) membershipPeers {
	peers := membershipPeers{complete: true}
	for gen, bindings := range pair {
		if len(bindings) == 0 {
			continue
		}
		last := bindings[len(bindings)-1]
		// Fastify orders only by port. Equal final ports have no stable owner.
		ambiguous := len(bindings) > 1 && bindings[len(bindings)-2].Port == last.Port
		for _, shadowed := range bindings[:len(bindings)-1] {
			if scope[shadowed.ID] {
				delete(scope, shadowed.ID)
				peers.complete = false
			}
		}
		if !scope[last.ID] {
			continue
		}
		ip, allocated := ips[last.ProfileID]
		if ambiguous || !peers.retain(last, c.AmneziaWGPublicKey, ip, allocated) {
			delete(scope, last.ID)
			peers.complete = false
			continue
		}
		if gen == 0 {
			c.AmneziaWGAllowedIP = ip
		} else {
			c.AmneziaWGAllowedIP3 = ip
		}
	}
	return peers
}

func (p *membershipPeers) retain(binding catalog.ServedBinding, key, ip string, allocated bool) bool {
	pool := servedAWGPool(binding)
	if key == "" || pool.subnet == "" {
		return false
	}
	req := AWGPeerRequest{ProfileID: binding.ProfileID, Subnet: pool.subnet}
	if !allocated {
		if pool.gateway == pool.first.Prev() && allocatableWGKey(key) {
			p.missing = append(p.missing, req)
		}
		return false
	}
	if pool.existing(ip).State != AWGPeerReady || ip == pool.gateway.String() {
		return false
	}
	if allocatableWGKey(key) {
		p.ready = append(p.ready, req)
	}
	return true
}

// The node accepts a standard base64 public key with exactly 32 decoded bytes.
// Avoid consuming a new pool slot for a user whose key cannot be applied.
func allocatableWGKey(key string) bool {
	if len(key) != 44 {
		return false
	}
	var raw [33]byte // MaxDecodedLen of the 44-byte representation.
	n, err := base64.StdEncoding.Strict().Decode(raw[:], []byte(key))
	return err == nil && n == 32
}

type servedPeerPool struct {
	awgPeerRange
	subnet  string
	gateway netip.Addr
}

// The agent increments the last octet of the literal interface address. A
// CIDR with host bits set could therefore claim a peer slot as its gateway.
func servedAWGPool(b catalog.ServedBinding) servedPeerPool {
	pool, ok := awgSubnet(b.AWGProfileSubnet)
	effective, valid := awgSubnet(b.AWGEffectiveSubnet)
	if !ok || !valid || pool != effective {
		return servedPeerPool{}
	}
	addr, subnet, err := net.ParseCIDR(b.AWGEffectiveSubnet)
	if err != nil {
		return servedPeerPool{}
	}
	gatewayBytes := [4]byte(addr.To4())
	gatewayBytes[3]++
	gateway := netip.AddrFrom4(gatewayBytes)
	if gateway.Compare(pool.first.Prev()) < 0 || gateway.Compare(pool.last) > 0 {
		return servedPeerPool{}
	}
	return servedPeerPool{awgPeerRange: pool, subnet: subnet.String(), gateway: gateway}
}
