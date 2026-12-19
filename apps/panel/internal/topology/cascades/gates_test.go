package cascades

import "testing"

func TestAllocateDirectionTagsNeverReusesExisting(t *testing.T) {
	got, next, err := AllocateDirectionTags(1, map[int]struct{}{1: {}, 3: {}}, 3)
	if err != nil {
		t.Fatal(err)
	}
	if next != 6 || len(got) != 3 || got[0] != 2 || got[1] != 4 || got[2] != 5 {
		t.Fatalf("got tags=%v next=%d", got, next)
	}
}

func TestAllocateDirectionTagsExhaustion(t *testing.T) {
	if _, _, err := AllocateDirectionTags(255, map[int]struct{}{}, 2); err == nil {
		t.Fatal("expected exhaustion")
	}
}
