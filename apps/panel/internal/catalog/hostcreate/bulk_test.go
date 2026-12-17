package hostcreate

import (
	"errors"
	"slices"
	"testing"

	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/catalog/hostinput"
)

func TestSelectBulkPortSkipsUsedAndOccupiedSocketsBeforeChecking(t *testing.T) {
	node := uuid.New()
	socket := bulkSocket{node: node, transport: "tcp"}
	used := map[bulkSocket]struct{}{}
	occupied := map[bulkSocket]struct{}{
		{node, 10000, "tcp"}: {},
		{node, 10001, "udp"}: {},
	}
	var inspected, selected []int
	for i := range 2 {
		picked, b, err := selectBulkPort(BulkInput{Index: i}, BulkRange{10000, 10002}, socket, used, occupied, func(port int) (plan, error) {
			inspected = append(inspected, port)
			return plan{node: node, port: int32(port)}, nil
		})
		if err != nil || b.id != uuid.Nil || b.port != picked.port {
			t.Fatalf("auto item %d: inconsistent assignment, err=%v", i, err)
		}
		used[picked] = struct{}{}
		selected = append(selected, int(picked.port))
	}
	want := []int{10001, 10002}
	if !slices.Equal(selected, want) || !slices.Equal(inspected, want) {
		t.Fatalf("selected=%v inspected=%v want=%v", selected, inspected, want)
	}

	fixed := BulkInput{Index: 2, Input: hostinput.Create{Port: new(10002)}}
	_, _, err := selectBulkPort(fixed, BulkRange{}, socket, used, occupied, func(int) (plan, error) {
		t.Fatal("checked a socket already reserved by the same batch")
		return plan{}, nil
	})
	var refusal *BulkError
	if !errors.As(err, &refusal) || refusal.Code != "BULK_DUPLICATE" || *refusal.Index != fixed.Index {
		t.Fatalf("fixed duplicate: %v", err)
	}
}

func TestNormalizeBulkRangeDefaultsAndBounds(t *testing.T) {
	r, err := normalizeBulkRange(BulkRange{})
	if err != nil || r.Start != DefaultBulkPortStart || r.End != DefaultBulkPortEnd {
		t.Fatalf("default range=%+v err=%v", r, err)
	}
	if _, err = normalizeBulkRange(BulkRange{Start: 1023, End: 5000}); err == nil {
		t.Fatal("accepted port below 1024")
	}
	if _, err = normalizeBulkRange(BulkRange{Start: 5000, End: 4000}); err == nil {
		t.Fatal("accepted reversed range")
	}
}

func TestBulkPlanHashIncludesAssignmentsAndInput(t *testing.T) {
	profile, node := uuid.New(), uuid.New()
	p := plan{id: uuid.New(), profile: profile, node: node, port: 10000, protocol: "xray"}
	items := []BulkInput{{Index: 0, Input: hostinput.Create{ProfileID: str(profile.String()), NodeID: str(node.String()), Remark: "one"}}}
	works := []bulkWork{{input: items[0].Input, plan: p, item: BulkPlanItem{Index: 0, ProfileID: profile.String(), NodeID: node.String(), Port: 10000, Transport: "tcp", WillCreateBinding: true, WillCreateHost: true}}}
	a := makeBulkPlan(items, works, BulkRange{10000, 10010})
	works[0].item.Port = 10001
	b := makeBulkPlan(items, works, BulkRange{10000, 10010})
	if a.PlanHash == b.PlanHash {
		t.Fatal("assignment change did not change plan hash")
	}
	items[0].Input.Remark = "two"
	c := makeBulkPlan(items, works, BulkRange{10000, 10010})
	if b.PlanHash == c.PlanHash {
		t.Fatal("input change did not change plan hash")
	}
}

func str(v string) *string { return &v }
