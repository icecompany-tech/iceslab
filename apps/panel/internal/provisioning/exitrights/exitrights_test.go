package exitrights

import (
	"crypto/sha1"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
)

func boolSet(values ...string) map[string]bool {
	result := make(map[string]bool, len(values))
	for _, value := range values {
		result[value] = true
	}
	return result
}

func testCandidate(id, pool string, scope Scope) Candidate {
	hash := sha1.Sum([]byte(id))
	publicIP := fmt.Sprintf("1.%d.%d.%d", int(hash[0]%250)+1, int(hash[1]%250)+1, int(hash[2]%250)+1)
	return Candidate{ID: id, PoolID: pool, NodeID: id + "-node", PublicIP: publicIP, Scope: scope, Weight: 1, Capacity: 100, Healthy: true, Confirmed: true, State: AddressConfirmed}
}

func testSharedRequest(user, pool, product string) Request {
	return Request{UserID: user, PoolID: pool, Product: product, ACL: ACL{BaseProducts: boolSet(product)}}
}

func TestACL01SevenCases(t *testing.T) {
	const pool = "pool-a"
	candidates := []Candidate{
		testCandidate("shared", pool, ScopeShared),
		testCandidate("group", pool, ScopeGroup),
		testCandidate("personal-a", pool, ScopePersonal),
		testCandidate("personal-b", pool, ScopePersonal),
		testCandidate("dedicated", pool, ScopeDedicated),
		testCandidate("socks", pool, ScopePersonal),
		testCandidate("ten", pool, ScopeShared),
	}
	candidates[1].GroupID = "squad-a"
	candidates[2].OwnerID = "user-a"
	candidates[3].OwnerID = "user-b"
	candidates[4].OwnerID = "user-dedicated"
	candidates[5].OwnerID = "user-socks"

	tests := []struct {
		name     string
		request  Request
		wantID   string
		priority int
	}{
		{name: "base tariff", request: testSharedRequest("base", pool, "base"), wantID: "shared", priority: 1},
		{name: "base plus Gemini group", request: Request{UserID: "member", SquadID: "squad-a", PoolID: pool, Product: "gemini", ACL: ACL{BaseProducts: boolSet("gemini"), GroupProducts: boolSet("gemini"), GroupResourceIDs: boolSet("group")}}, wantID: "group", priority: 2},
		{name: "personal address user a", request: Request{UserID: "user-a", PoolID: pool, Product: "personal", ACL: ACL{PersonalProducts: boolSet("personal"), PersonalIDs: boolSet("personal-a")}}, wantID: "personal-a", priority: 3},
		{name: "dedicated VPS", request: Request{UserID: "user-dedicated", PoolID: pool, Product: "dedicated", ACL: ACL{PersonalProducts: boolSet("dedicated"), DedicatedNodeIDs: boolSet("dedicated-node")}}, wantID: "dedicated", priority: 3},
		{name: "personal SOCKS", request: Request{UserID: "user-socks", PoolID: pool, Product: "socks", ACL: ACL{PersonalProducts: boolSet("socks"), PersonalIDs: boolSet("socks")}}, wantID: "socks", priority: 3},
		{name: "ten addresses only", request: testSharedRequest("ten-user", pool, "ten"), wantID: "shared", priority: 1},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			allocator, err := NewAllocator(candidates)
			if err != nil {
				t.Fatal(err)
			}
			assignment, err := allocator.Assign(tc.request)
			if err != nil || assignment.CandidateID != tc.wantID || assignment.Priority != tc.priority {
				t.Fatalf("assignment=%+v err=%v", assignment, err)
			}
		})
	}

	allocator, err := NewAllocator(candidates)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := allocator.Assign(Request{UserID: "squad-leaver", SquadID: "squad-a", PoolID: pool, Product: "group", ACL: ACL{GroupProducts: boolSet("group"), GroupResourceIDs: boolSet("group")}}); err != nil {
		t.Fatal(err)
	}
	if _, err := allocator.Assign(Request{UserID: "squad-leaver", SquadID: "squad-b", PoolID: pool, Product: "group", ACL: ACL{GroupProducts: boolSet("group"), GroupResourceIDs: boolSet("other")}}); !errors.Is(err, ErrNoAccess) {
		t.Fatalf("group removal err=%v, want ErrNoAccess", err)
	}
}

func TestIP03Balances300UsersAcrossFourEqualAddresses(t *testing.T) {
	candidates := make([]Candidate, 4)
	for i := range candidates {
		candidates[i] = testCandidate(fmt.Sprintf("ip-%d", i), "pool", ScopeShared)
		candidates[i].PublicIP = fmt.Sprintf("1.1.1.%d", i+1)
	}
	allocator, err := NewAllocator(candidates)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 300; i++ {
		if _, err := allocator.Assign(testSharedRequest(fmt.Sprintf("user-%03d", i), "pool", "base")); err != nil {
			t.Fatalf("user %d: %v", i, err)
		}
	}
	for _, candidate := range candidates {
		if got := allocator.Load(candidate.ID); got < 70 || got > 80 {
			t.Fatalf("candidate %s load=%d, want 70..80", candidate.ID, got)
		}
	}
}

func TestIP03RejectsThe401stUserAtCapacity(t *testing.T) {
	candidates := make([]Candidate, 4)
	for i := range candidates {
		candidates[i] = testCandidate(fmt.Sprintf("ip-%d", i), "pool", ScopeShared)
		candidates[i].PublicIP = fmt.Sprintf("1.1.1.%d", i+1)
	}
	allocator, err := NewAllocator(candidates)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 400; i++ {
		if _, err := allocator.Assign(testSharedRequest(fmt.Sprintf("user-%03d", i), "pool", "base")); err != nil {
			t.Fatalf("user %d: %v", i, err)
		}
	}
	if _, err := allocator.Assign(testSharedRequest("user-401", "pool", "base")); !errors.Is(err, ErrCapacity) {
		t.Fatalf("401st user err=%v, want ErrCapacity", err)
	}
	for _, candidate := range candidates {
		if got := allocator.Load(candidate.ID); got != 100 {
			t.Fatalf("candidate %s load=%d, want 100", candidate.ID, got)
		}
	}
}

func TestInventoryRequiresTwoObserversAndNeverSellsStaleOrDuplicateIP(t *testing.T) {
	node := uuid.New()
	snapshot := AddressSnapshot{Schema: 1, NodeID: node.String(), Generation: uuid.New().String(), Revision: "1", ObservedAt: "2026-12-26T06:45:00Z"}
	snapshot.Addresses = []AddressObservation{
		{ID: StableAddressID(node, "ens3", "10.1.2.3").String(), Interface: "ens3", LocalIP: "10.1.2.3", PrefixLength: 24, Up: true, Kind: AddressKindHost, Observations: []AddressProbe{{Observer: "first", PublicIP: "1.1.1.1", Status: ProbeOK}, {Observer: "second", PublicIP: "1.1.1.1", Status: ProbeOK}}},
		{ID: StableAddressID(node, "ens4", "10.1.2.4").String(), Interface: "ens4", LocalIP: "10.1.2.4", PrefixLength: 24, Up: true, Kind: AddressKindHost, Observations: []AddressProbe{{Observer: "first", PublicIP: "1.1.1.1", Status: ProbeOK}, {Observer: "second", PublicIP: "1.1.1.1", Status: ProbeOK}}},
		{ID: StableAddressID(node, "eth1", "10.1.2.5").String(), Interface: "eth1", LocalIP: "10.1.2.5", PrefixLength: 24, Up: true, Kind: AddressKindHost, Observations: []AddressProbe{{Observer: "first", PublicIP: "1.1.1.2", Status: ProbeOK}}},
		{ID: StableAddressID(node, "gre1", "10.1.2.6").String(), Interface: "gre1", LocalIP: "10.1.2.6", PrefixLength: 24, Up: true, Kind: AddressKindTunnel, Observations: []AddressProbe{{Observer: "first", PublicIP: "1.1.1.3", Status: ProbeOK}, {Observer: "second", PublicIP: "1.1.1.3", Status: ProbeOK}}},
	}
	status, assessments, err := AssessSnapshot(snapshot, time.Date(2026, 12, 26, 6, 46, 0, 0, time.UTC), time.Hour)
	if err != nil || status != InventoryUnknown {
		t.Fatalf("status=%s err=%v", status, err)
	}
	if assessments[0].State != AddressConflict || assessments[1].State != AddressConflict || assessments[2].State != AddressUnverified || assessments[3].State != AddressExcluded {
		t.Fatalf("assessments=%+v", assessments)
	}
	staleSnapshot := snapshot
	staleSnapshot.Addresses = staleSnapshot.Addresses[:1]
	status, assessments, err = AssessSnapshot(staleSnapshot, time.Date(2026, 12, 26, 8, 0, 0, 0, time.UTC), time.Hour)
	if err != nil || status != InventoryStale || assessments[0].State != AddressUnverified {
		t.Fatalf("stale status=%s assessments=%+v err=%v", status, assessments, err)
	}
}

func TestInventoryEmptyAndMalformedObserverAreNotUnsupportedOrSellable(t *testing.T) {
	node := uuid.New()
	snapshot := AddressSnapshot{Schema: 1, NodeID: node.String(), Generation: uuid.New().String(), Revision: "1", ObservedAt: "2026-12-26T06:45:00Z", Addresses: []AddressObservation{}, Routes: []AddressRoute{}}
	status, assessments, err := AssessSnapshot(snapshot, time.Date(2026, 12, 26, 6, 46, 0, 0, time.UTC), time.Hour)
	if err != nil || status != InventoryUnknown || len(assessments) != 0 {
		t.Fatalf("empty status=%s assessments=%v err=%v", status, assessments, err)
	}
	snapshot.Addresses = []AddressObservation{{ID: StableAddressID(node, "ens3", "10.1.2.3").String(), Interface: "ens3", LocalIP: "10.1.2.3", PrefixLength: 24, Up: true, Kind: AddressKindHost, Observations: []AddressProbe{{Observer: "https://observer.invalid", Status: ProbeUnavailable}}}}
	if _, _, err := AssessSnapshot(snapshot, time.Now().UTC(), time.Hour); !errors.Is(err, ErrInvalidSnapshot) {
		t.Fatalf("malformed observer err=%v", err)
	}
}

func TestStableAddressIDMatchesNodeGoldenNamespaceAndEscapedInterface(t *testing.T) {
	path := filepath.Join("..", "..", "..", "..", "node", "internal", "addressinventory", "testdata", "address_snapshot_v1.json")
	payload, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var snapshot AddressSnapshot
	if err := json.Unmarshal(payload, &snapshot); err != nil {
		t.Fatal(err)
	}
	now, err := time.Parse(time.RFC3339Nano, snapshot.ObservedAt)
	if err != nil {
		t.Fatal(err)
	}
	status, got, err := AssessSnapshot(snapshot, now, time.Minute)
	if err != nil || status != InventoryReady || len(got) != 3 {
		t.Fatalf("NODE golden: status=%s addresses=%d err=%v", status, len(got), err)
	}
	for i, want := range []AddressState{AddressConfirmed, AddressUnverified, AddressExcluded} {
		if got[i].State != want || got[i].ID != snapshot.Addresses[i].ID || got[i].Interface != snapshot.Addresses[i].Interface {
			t.Fatalf("NODE golden: address %d lost state, ID or wire label", i)
		}
	}
	if !strings.HasPrefix(got[2].Interface, "ifname:") {
		t.Fatal("golden must exercise an escaped name")
	}
}

func TestAssessSnapshotInterfaceAndPrefix(t *testing.T) {
	now := time.Date(2026, 12, 27, 1, 0, 0, 0, time.UTC)
	node := uuid.New()
	for _, tc := range []struct {
		name, label, raw string
		prefix           int
		valid            bool
	}{
		{"raw bytes", "ifname:726177ff", "raw\xff", 32, true},
		{"escape once", "ifname:69666e616d653a3631356364306231", "ifname:615cd0b1", 24, true},
		{"empty hex", "ifname:", "ifname:", 24, false},
		{"odd hex", "ifname:abc", "ifname:abc", 24, false},
		{"invalid hex", "ifname:zz", "ifname:zz", 24, false},
		{"upper case hex", "ifname:726177FF", "raw\xff", 24, false},
		{"redundant escape", "ifname:65746830", "eth0", 24, false},
		{"NUL", "ifname:610062", "a\x00b", 24, false},
		{"unsafe raw", "eth\\0", "eth\\0", 24, false},
		{"wrong id from wire", "ifname:726177ff", "ifname:726177ff", 24, false},
		{"IPv4 prefix too wide", "eth0", "eth0", 33, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const ip = "10.0.0.8"
			snapshot := AddressSnapshot{Schema: 1, NodeID: node.String(), Generation: uuid.New().String(), Revision: "1", ObservedAt: now.Format(time.RFC3339),
				Addresses: []AddressObservation{{ID: StableAddressID(node, tc.raw, ip).String(), Interface: tc.label, LocalIP: ip, PrefixLength: tc.prefix, Kind: AddressKindHost, Up: true,
					Observations: []AddressProbe{{Observer: "first", Status: ProbeOK, PublicIP: "1.1.1.1"}, {Observer: "second", Status: ProbeOK, PublicIP: "1.1.1.1"}}}}}
			status, got, err := AssessSnapshot(snapshot, now, time.Minute)
			if tc.valid {
				if err != nil || status != InventoryReady || len(got) != 1 || got[0].Interface != tc.label {
					t.Fatalf("canonical label refused or rewritten: %v", err)
				}
			} else if !errors.Is(err, ErrInvalidSnapshot) || status != InventoryUnknown || got != nil {
				t.Fatalf("malformed snapshot produced status=%s, err=%v", status, err)
			}
		})
	}
}

func TestGrantThenDenyAndChangeProductDoesNotReuseOldAssignment(t *testing.T) {
	candidate := testCandidate("personal", "pool", ScopePersonal)
	candidate.OwnerID = "user"
	allocator, err := NewAllocator([]Candidate{candidate})
	if err != nil {
		t.Fatal(err)
	}
	grant := Request{UserID: "user", PoolID: "pool", Product: "old", ACL: ACL{PersonalProducts: boolSet("old"), PersonalIDs: boolSet("personal")}}
	first, err := allocator.Assign(grant)
	if err != nil {
		t.Fatal(err)
	}
	denied := grant
	denied.Product = "new"
	if _, err := allocator.Assign(denied); !errors.Is(err, ErrNoAccess) {
		t.Fatalf("changed denied product err=%v", err)
	}
	if got := allocator.Load(candidate.ID); got != 1 {
		t.Fatalf("denial changed load=%d", got)
	}
	allowed := denied
	allowed.ACL.PersonalProducts = boolSet("new")
	second, err := allocator.Assign(allowed)
	if err != nil || second.ID != first.ID || second.Product != "new" {
		t.Fatalf("allowed product update assignment=%+v err=%v", second, err)
	}
}

func TestHigherPriorityPurchaseDoesNotReuseLowerPriorityAssignment(t *testing.T) {
	shared := testCandidate("shared", "pool", ScopeShared)
	personal := testCandidate("personal", "pool", ScopePersonal)
	personal.OwnerID = "user"
	allocator, err := NewAllocator([]Candidate{shared, personal})
	if err != nil {
		t.Fatal(err)
	}
	sharedRequest := testSharedRequest("user", "pool", "base")
	first, err := allocator.Assign(sharedRequest)
	if err != nil || first.CandidateID != "shared" {
		t.Fatalf("initial shared assignment=%+v err=%v", first, err)
	}
	personalRequest := Request{UserID: "user", PoolID: "pool", Product: "personal", ACL: ACL{BaseProducts: boolSet("personal"), PersonalProducts: boolSet("personal"), PersonalIDs: boolSet("personal")}}
	second, err := allocator.Assign(personalRequest)
	if err != nil || second.CandidateID != "personal" || allocator.Load("shared") != 0 {
		t.Fatalf("higher priority assignment=%+v err=%v loads shared=%d", second, err, allocator.Load("shared"))
	}
	denied := personalRequest
	denied.ACL.PersonalProducts = nil
	denied.ACL.BaseProducts = nil
	if _, err := allocator.Assign(denied); !errors.Is(err, ErrNoAccess) {
		t.Fatalf("denied private request err=%v", err)
	}
}

func TestEqualPriorityPersonalCandidatesChooseDeterministically(t *testing.T) {
	a := testCandidate("personal-a", "pool", ScopePersonal)
	b := testCandidate("personal-b", "pool", ScopePersonal)
	a.OwnerID, b.OwnerID = "user", "user"
	allocator, err := NewAllocator([]Candidate{b, a})
	if err != nil {
		t.Fatal(err)
	}
	request := Request{UserID: "user", PoolID: "pool", Product: "personal", ACL: ACL{PersonalProducts: boolSet("personal"), PersonalIDs: boolSet("personal-a", "personal-b")}}
	assignment, err := allocator.Assign(request)
	if err != nil || assignment.CandidateID != "personal-a" {
		t.Fatalf("equal-priority assignment=%+v err=%v", assignment, err)
	}
}

func TestPersonalRefusalDoesNotFallbackToShared(t *testing.T) {
	personal := testCandidate("personal", "pool", ScopePersonal)
	personal.OwnerID, personal.Healthy = "user", false
	shared := testCandidate("shared", "pool", ScopeShared)
	allocator, err := NewAllocator([]Candidate{personal, shared})
	if err != nil {
		t.Fatal(err)
	}
	request := Request{UserID: "user", PoolID: "pool", Product: "vpn", ACL: ACL{BaseProducts: boolSet("vpn"), PersonalProducts: boolSet("vpn"), PersonalIDs: boolSet("personal")}}
	if _, err := allocator.Assign(request); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("personal refusal err=%v", err)
	}
	if allocator.Load("shared") != 0 {
		t.Fatal("personal refusal fell back to shared")
	}
}

func TestUnverifiedCandidateCannotBeSoldEvenWhenConfirmedFlagIsTrue(t *testing.T) {
	candidate := testCandidate("unverified", "pool", ScopeShared)
	candidate.State = AddressUnverified
	allocator, err := NewAllocator([]Candidate{candidate})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := allocator.Assign(testSharedRequest("user", "pool", "base")); !errors.Is(err, ErrUnconfirmed) {
		t.Fatalf("unverified candidate err=%v", err)
	}
}

func TestConcurrentLastSlotHasOneWinner(t *testing.T) {
	candidate := testCandidate("one", "pool", ScopeShared)
	candidate.Capacity = 1
	allocator, err := NewAllocator([]Candidate{candidate})
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	results := make(chan error, 2)
	for _, user := range []string{"one", "two"} {
		wg.Add(1)
		go func(user string) {
			defer wg.Done()
			_, err := allocator.Assign(testSharedRequest(user, "pool", "base"))
			results <- err
		}(user)
	}
	wg.Wait()
	close(results)
	var success, capacity int
	for err := range results {
		switch {
		case err == nil:
			success++
		case errors.Is(err, ErrCapacity):
			capacity++
		default:
			t.Fatalf("unexpected concurrent error=%v", err)
		}
	}
	if success != 1 || capacity != 1 || allocator.Load(candidate.ID) != 1 {
		t.Fatalf("success=%d capacity=%d load=%d", success, capacity, allocator.Load(candidate.ID))
	}
}

func TestFailureCasesT14T19T26(t *testing.T) {
	if _, err := NewAllocator([]Candidate{testCandidate("duplicate", "pool", ScopeShared), testCandidate("duplicate", "pool", ScopeShared)}); !errors.Is(err, ErrConflict) {
		t.Fatalf("duplicate candidate err=%v", err)
	}
	personal := testCandidate("personal", "pool", ScopePersonal)
	personal.OwnerID = "other"
	allocator, err := NewAllocator([]Candidate{personal})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := allocator.Assign(Request{UserID: "user", PoolID: "pool", Product: "personal", ACL: ACL{PersonalProducts: boolSet("personal"), PersonalIDs: boolSet("personal")}}); !errors.Is(err, ErrNoAccess) {
		t.Fatalf("wrong owner err=%v", err)
	}
	candidate := testCandidate("rollback", "pool", ScopeShared)
	candidate.Capacity = 1
	allocator, err = NewAllocator([]Candidate{candidate})
	if err != nil {
		t.Fatal(err)
	}
	first, err := allocator.Assign(testSharedRequest("first", "pool", "base"))
	if err != nil {
		t.Fatal(err)
	}
	if second, err := allocator.Assign(testSharedRequest("first", "pool", "base")); err != nil || second.ID != first.ID {
		t.Fatalf("retry not idempotent assignment=%+v err=%v", second, err)
	}
	if _, err := allocator.Assign(testSharedRequest("second", "pool", "base")); !errors.Is(err, ErrCapacity) {
		t.Fatalf("full slot err=%v", err)
	}
	if !allocator.Release(testSharedRequest("first", "pool", "base")) {
		t.Fatal("expected explicit release")
	}
	if _, err := allocator.Assign(testSharedRequest("second", "pool", "base")); err != nil {
		t.Fatalf("post-release assignment err=%v", err)
	}
}

func TestCanonicalPublicIPIsTheUniqueAllocatorResource(t *testing.T) {
	a := testCandidate("ip-a", "pool-a", ScopeShared)
	b := testCandidate("ip-b", "pool-b", ScopeShared)
	b.PublicIP = a.PublicIP
	if _, err := NewAllocator([]Candidate{a, b}); !errors.Is(err, ErrConflict) {
		t.Fatalf("duplicate public IP err=%v", err)
	}
	for _, raw := range []string{"::ffff:1.1.1.1", "1.01.1.1", "2001:0db8::1", "100.64.1.1"} {
		candidate := testCandidate("bad-"+raw, "pool", ScopeShared)
		candidate.PublicIP = raw
		if _, err := NewAllocator([]Candidate{candidate}); !errors.Is(err, ErrConflict) {
			t.Fatalf("non-canonical or reserved IP %q err=%v", raw, err)
		}
	}
}

func TestDedicatedNodeCannotOverlapSeparateAddressCandidates(t *testing.T) {
	dedicated := testCandidate("dedicated", "pool", ScopeDedicated)
	dedicated.NodeID = "node-1"
	other := testCandidate("other", "pool", ScopeShared)
	other.NodeID = "node-1"
	if _, err := NewAllocator([]Candidate{dedicated, other}); !errors.Is(err, ErrConflict) {
		t.Fatalf("dedicated overlap err=%v", err)
	}
	if _, err := NewAllocator([]Candidate{other, dedicated}); !errors.Is(err, ErrConflict) {
		t.Fatalf("reverse dedicated overlap err=%v", err)
	}
}
