package exitrights

import (
	"errors"
	"strings"
	"testing"
	"time"
)

func TestDedicatedNodeIdentityAllocator(t *testing.T) {
	for _, tt := range dedicatedIdentityCases() {
		t.Run(tt.name, func(t *testing.T) {
			for _, request := range tt.requests {
				allocator, err := NewAllocator([]Candidate{request.Candidate})
				if err != nil {
					t.Fatalf("individual candidate was rejected: %v", err)
				}
				got, err := allocator.Assign(request.Request)
				if err != nil || got.CandidateID != request.Candidate.ID {
					t.Fatal("individual candidate was not assignable under its ACL")
				}
			}

			allocator, err := NewAllocator([]Candidate{tt.requests[0].Candidate, tt.requests[1].Candidate})
			if tt.conflict {
				if !errors.Is(err, ErrConflict) {
					t.Fatalf("combined allocator error = %v, want ErrConflict", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("allocator rejected distinct legacy nodes: %v", err)
			}
			for _, request := range tt.requests {
				got, err := allocator.Assign(request.Request)
				if err != nil || got.CandidateID != request.Candidate.ID {
					t.Fatal("distinct legacy node was not assignable under its ACL")
				}
			}
		})
	}
}

func TestDedicatedNodeIdentityLeaseManager(t *testing.T) {
	for _, tt := range dedicatedIdentityCases() {
		t.Run(tt.name, func(t *testing.T) {
			manager := NewLeaseManager()
			first, err := manager.Reserve(tt.requests[0])
			if err != nil || first.State != LeaseReserved || first.CandidateID != tt.requests[0].Candidate.ID {
				t.Fatalf("first reservation failed: %v", err)
			}

			second, err := manager.Reserve(tt.requests[1])
			if tt.conflict {
				if !errors.Is(err, ErrLeaseConflict) {
					t.Fatalf("second reservation error = %v, want ErrLeaseConflict", err)
				}
				return
			}
			if err != nil || second.State != LeaseReserved || second.CandidateID != tt.requests[1].Candidate.ID || second.ID == first.ID {
				t.Fatalf("second reservation on a distinct legacy node failed: %v", err)
			}
		})
	}
}

type dedicatedIdentityCase struct {
	name     string
	requests [2]LeaseRequest
	conflict bool
}

func dedicatedIdentityCases() []dedicatedIdentityCase {
	const lower = "a1b2c3d4-e5f6-4789-8abc-def012345678"
	upper := strings.ToUpper(lower)
	var cases []dedicatedIdentityCase
	for _, other := range []Scope{ScopeShared, ScopeGroup, ScopePersonal} {
		for _, nodes := range []struct {
			name, dedicated, other string
			conflict               bool
		}{
			{"dedicated-lowercase", lower, upper, true},
			{"dedicated-uppercase", upper, lower, true},
			{"dedicated-compact", strings.ReplaceAll(upper, "-", ""), lower, true},
			{"dedicated-braced", "{" + upper + "}", lower, true},
			{"dedicated-four", lower, "a1b2-c3d4-e5f6-4789-8abc-def0-1234-5678", true},
			{"distinct-legacy-names", "legacy-node", "LEGACY-NODE", false},
		} {
			dedicated := dedicatedIdentityRequest(ScopeDedicated, nodes.dedicated, "1.1.1.9")
			companion := dedicatedIdentityRequest(other, nodes.other, "1.1.1.10")
			prefix := nodes.name + "/" + string(other)
			cases = append(cases,
				dedicatedIdentityCase{prefix + "/dedicated-first", [2]LeaseRequest{dedicated, companion}, nodes.conflict},
				dedicatedIdentityCase{prefix + "/other-first", [2]LeaseRequest{companion, dedicated}, nodes.conflict},
			)
		}
	}
	return cases
}

func dedicatedIdentityRequest(scope Scope, node, ip string) LeaseRequest {
	input := leaseTestInput("operation-"+string(scope), "owner-"+string(scope), time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC))
	input.Candidate.ID = "candidate-" + string(scope)
	input.Candidate.NodeID, input.Candidate.PublicIP, input.Candidate.Scope = node, ip, scope
	switch scope {
	case ScopeDedicated:
		input.Request.ACL = ACL{PersonalProducts: boolSet(input.Request.Product), DedicatedNodeIDs: boolSet(node)}
	case ScopePersonal:
		input.Request.ACL = ACL{PersonalProducts: boolSet(input.Request.Product), PersonalIDs: boolSet(input.Candidate.ID)}
	case ScopeGroup:
		input.Candidate.OwnerID = ""
		input.Candidate.GroupID = "test-squad"
		input.Request.SquadID = input.Candidate.GroupID
		input.Request.ACL = ACL{GroupProducts: boolSet(input.Request.Product), GroupResourceIDs: boolSet(input.Candidate.ID)}
	case ScopeShared:
		input.Candidate.OwnerID = ""
		input.Request.ACL = ACL{BaseProducts: boolSet(input.Request.Product)}
	}
	return input
}
