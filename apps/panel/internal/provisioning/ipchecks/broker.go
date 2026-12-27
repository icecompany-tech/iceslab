package ipchecks

import (
	"errors"
	"net/netip"
	"strings"
	"time"
	"unicode"

	wire "github.com/icecompany-tech/iceslab/packages/contract"
)

type BrokerEndpoint struct {
	Host string
	Port uint16
}

type BrokerPolicy struct {
	Ref       CheckRef
	Endpoints []BrokerEndpoint
}

type BrokerRequest struct {
	Scheme     string
	Host       string
	Port       uint16
	RouteID    string
	DNSRouteID string
	Redirect   bool
}

// BrokerDNSProof is produced by an independent observer after DNS resolution
// on the declared route. It is evidence, not a resolver and not a dialer.
type BrokerDNSProof struct {
	Ref        CheckRef
	ObserverID string
	Host       string
	RouteID    string
	DNSRouteID string
	IPs        []string
	ObservedAt time.Time
}

type VerifiedBrokerTarget struct {
	Host       string
	Port       uint16
	IP         netip.Addr
	RouteID    string
	DNSRouteID string
	Redirect   bool
}

var (
	ErrBrokerInvalidRequest = errors.New("invalid broker request")
	ErrBrokerNotApproved    = errors.New("broker endpoint is not approved")
	ErrBrokerProof          = errors.New("broker DNS proof is invalid or stale")
	ErrBrokerPrivateIP      = errors.New("broker DNS proof contains a private or service IP")
	ErrBrokerAmbiguousIP    = errors.New("broker DNS proof does not identify one IP")
)

// VerifyBrokerTarget must run before every outbound request and every
// redirect. The returned IP is the only address a connector may use; callers
// must not resolve the host again after this function returns.
func VerifyBrokerTarget(def VersionedDefinition, policy BrokerPolicy, request BrokerRequest, proof BrokerDNSProof, now time.Time) (VerifiedBrokerTarget, error) {
	if err := def.Validate(); err != nil {
		return VerifiedBrokerTarget{}, err
	}
	if policy.Ref != def.Ref() || proof.Ref != def.Ref() || request.Scheme != "https" || request.Port == 0 ||
		request.RouteID != def.RouteID || request.DNSRouteID != def.DNSRouteID || now.IsZero() {
		return VerifiedBrokerTarget{}, ErrBrokerInvalidRequest
	}
	host, err := canonicalBrokerHost(request.Host)
	if err != nil || proof.Host != host || proof.RouteID != def.RouteID || proof.DNSRouteID != def.DNSRouteID || !validToken(proof.ObserverID) {
		return VerifiedBrokerTarget{}, ErrBrokerProof
	}
	if !now.After(proof.ObservedAt) || now.Sub(proof.ObservedAt) > MaxSourceSnapshotAge {
		return VerifiedBrokerTarget{}, ErrBrokerProof
	}
	approved := false
	for _, endpoint := range policy.Endpoints {
		approvedHost, hostErr := canonicalBrokerHost(endpoint.Host)
		if hostErr == nil && endpoint.Port != 0 && approvedHost == host && endpoint.Port == request.Port {
			approved = true
			break
		}
	}
	if !approved {
		return VerifiedBrokerTarget{}, ErrBrokerNotApproved
	}
	if len(proof.IPs) != 1 {
		return VerifiedBrokerTarget{}, ErrBrokerAmbiguousIP
	}
	address, err := parseCanonicalIP(proof.IPs[0])
	if err != nil || !wire.IsPublicAddress(address) {
		return VerifiedBrokerTarget{}, ErrBrokerPrivateIP
	}
	return VerifiedBrokerTarget{Host: host, Port: request.Port, IP: address, RouteID: def.RouteID, DNSRouteID: def.DNSRouteID, Redirect: request.Redirect}, nil
}

func publicEvidenceIP(value string) bool {
	addr, err := parseCanonicalIP(value)
	return err == nil && wire.IsPublicAddress(addr)
}

func canonicalBrokerHost(host string) (string, error) {
	host = strings.ToLower(strings.TrimSuffix(host, "."))
	if host == "" || len(host) > 253 || strings.ContainsAny(host, "/@\\:_%") || strings.IndexFunc(host, unicode.IsSpace) >= 0 {
		return "", ErrBrokerInvalidRequest
	}
	if _, err := netip.ParseAddr(host); err == nil {
		return "", ErrBrokerInvalidRequest
	}
	labels := strings.Split(host, ".")
	if len(labels) < 2 {
		return "", ErrBrokerInvalidRequest
	}
	for _, label := range labels {
		if label == "" || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return "", ErrBrokerInvalidRequest
		}
		for _, r := range label {
			if (r < 'a' || r > 'z') && (r < '0' || r > '9') && r != '-' {
				return "", ErrBrokerInvalidRequest
			}
		}
	}
	return host, nil
}
