package ipchecks

import (
	"errors"
	"testing"
	"time"
)

func TestVerifyBrokerTargetReturnsPinnedIPForRequestAndRedirect(t *testing.T) {
	def := mustVersionedDefinition(t)
	now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	policy := BrokerPolicy{Ref: def.Ref(), Endpoints: []BrokerEndpoint{{Host: "broker.example", Port: 443}}}
	proof := BrokerDNSProof{Ref: def.Ref(), ObserverID: "dns-observer-a", Host: "broker.example", RouteID: def.RouteID, DNSRouteID: def.DNSRouteID, IPs: []string{"8.8.8.8"}, ObservedAt: now.Add(-time.Second)}
	for _, redirect := range []bool{false, true} {
		request := BrokerRequest{Scheme: "https", Host: "broker.example", Port: 443, RouteID: def.RouteID, DNSRouteID: def.DNSRouteID, Redirect: redirect}
		verified, err := VerifyBrokerTarget(def, policy, request, proof, now)
		if err != nil || verified.IP.String() != "8.8.8.8" || verified.Redirect != redirect || verified.Host != "broker.example" {
			t.Fatalf("redirect=%v verified=%+v err=%v", redirect, verified, err)
		}
	}
}

func TestVerifyBrokerTargetRefusesUnapprovedAndUnsafeProofs(t *testing.T) {
	def := mustVersionedDefinition(t)
	now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	policy := BrokerPolicy{Ref: def.Ref(), Endpoints: []BrokerEndpoint{{Host: "broker.example", Port: 443}}}
	baseRequest := BrokerRequest{Scheme: "https", Host: "broker.example", Port: 443, RouteID: def.RouteID, DNSRouteID: def.DNSRouteID}
	baseProof := BrokerDNSProof{Ref: def.Ref(), ObserverID: "dns-observer-a", Host: "broker.example", RouteID: def.RouteID, DNSRouteID: def.DNSRouteID, IPs: []string{"8.8.8.8"}, ObservedAt: now.Add(-time.Second)}
	for _, ip := range []string{"0.0.0.2", "240.0.0.9", "64:ff9b::a00:1", "2002:a00:1::", "3fff::1", "169.254.169.254", "2001::a", "::192.168.1.1"} {
		request := baseRequest
		request.Redirect = true
		if _, err := VerifyBrokerTarget(def, policy, request, brokerProof(baseProof, ip), now); !errors.Is(err, ErrBrokerPrivateIP) {
			t.Fatal("permitted a non-public redirect")
		}
	}
	tests := []struct {
		name    string
		request BrokerRequest
		proof   BrokerDNSProof
		want    error
	}{
		{name: "plain HTTP", request: BrokerRequest{Scheme: "http", Host: baseRequest.Host, Port: 443, RouteID: def.RouteID, DNSRouteID: def.DNSRouteID}, proof: baseProof, want: ErrBrokerInvalidRequest},
		{name: "unapproved host", request: BrokerRequest{Scheme: "https", Host: "other.example", Port: 443, RouteID: def.RouteID, DNSRouteID: def.DNSRouteID}, proof: baseProof, want: ErrBrokerProof},
		{name: "wrong port", request: BrokerRequest{Scheme: "https", Host: baseRequest.Host, Port: 8443, RouteID: def.RouteID, DNSRouteID: def.DNSRouteID}, proof: baseProof, want: ErrBrokerNotApproved},
		{name: "private IP", request: baseRequest, proof: brokerProof(baseProof, "10.0.0.2"), want: ErrBrokerPrivateIP},
		{name: "loopback IP", request: baseRequest, proof: brokerProof(baseProof, "127.0.0.1"), want: ErrBrokerPrivateIP},
		{name: "mapped IPv4", request: baseRequest, proof: brokerProof(baseProof, "::ffff:8.8.8.8"), want: ErrBrokerPrivateIP},
		{name: "zone IP", request: baseRequest, proof: brokerProof(baseProof, "fe80::1%eth0"), want: ErrBrokerPrivateIP},
		{name: "ambiguous DNS", request: baseRequest, proof: BrokerDNSProof{Ref: def.Ref(), ObserverID: "dns-observer-a", Host: baseProof.Host, RouteID: def.RouteID, DNSRouteID: def.DNSRouteID, IPs: []string{"8.8.8.8", "1.1.1.1"}, ObservedAt: baseProof.ObservedAt}, want: ErrBrokerAmbiguousIP},
		{name: "stale proof", request: baseRequest, proof: brokerProofAt(baseProof, "8.8.8.8", now.Add(-MaxSourceSnapshotAge-time.Second)), want: ErrBrokerProof},
		{name: "wrong route", request: BrokerRequest{Scheme: "https", Host: baseRequest.Host, Port: 443, RouteID: "wrong", DNSRouteID: def.DNSRouteID}, proof: baseProof, want: ErrBrokerInvalidRequest},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := VerifyBrokerTarget(def, policy, tc.request, tc.proof, now); !errors.Is(err, tc.want) {
				t.Fatalf("error=%v, want %v", err, tc.want)
			}
		})
	}
}

func brokerProof(proof BrokerDNSProof, ip string) BrokerDNSProof {
	return brokerProofAt(proof, ip, proof.ObservedAt)
}

func brokerProofAt(proof BrokerDNSProof, ip string, at time.Time) BrokerDNSProof {
	proof.IPs = []string{ip}
	proof.ObservedAt = at
	return proof
}
