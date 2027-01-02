package cascadeconfig

import (
	"reflect"
	"testing"
)

func TestClosedEntryGateProtectsTagsFromStaleRoster(t *testing.T) {
	rules := []Obj{
		{"type": "field", "domain": []string{"domain:local.test"}, "outboundTag": "direct"},
		{"type": "field", "vlessRoute": "1", "outboundTag": "one"},
		{"type": "field", "vlessRoute": "2", "outboundTag": "two"},
	}
	allowed := map[string]map[int]bool{
		"current-a": {1: true, 2: true},
		"current-b": {1: true},
	}
	want := []Obj{
		rules[0],
		{"type": "field", "vlessRoute": "1", "outboundTag": "one", "user": []string{"current-a", "current-b"}},
		{"type": "field", "vlessRoute": "2", "outboundTag": "two", "user": []string{"current-a"}},
		{"type": "field", "vlessRoute": "1,2", "outboundTag": "blocked"},
	}
	if got := applyEntryUserGate(rules, allowed, true); !reflect.DeepEqual(got, want) {
		t.Fatalf("closed entry gate = %#v", got)
	}
}
