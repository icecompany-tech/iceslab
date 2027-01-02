package steps

import "testing"

func TestRestoredAndPolled(t *testing.T) {
	add := coreEvent{Kind: "add", User: "anna"}
	remove := coreEvent{Kind: "remove", User: "anna"}
	poll := coreEvent{Kind: "stats", Count: 1}
	for _, tc := range []struct {
		name   string
		events []coreEvent
		want   bool
	}{
		{"restored", []coreEvent{add, poll, remove, add, poll}, true},
		{"old poll", []coreEvent{add, poll, remove, add}, false},
		{"still removed", []coreEvent{add, poll, remove, poll}, false},
		{"never admitted", []coreEvent{remove, add, poll}, false},
		{"other user", []coreEvent{add, remove, {Kind: "add", User: "bob"}, poll}, false},
		{"empty roster", []coreEvent{add, remove, add, {Kind: "stats"}}, false},
		{"removed again", []coreEvent{add, remove, add, poll, remove}, false},
		{"duplicate add", []coreEvent{add, poll, add, poll}, false},
	} {
		if got := restoredAndPolled(tc.events, "anna"); got != tc.want {
			t.Errorf("%s: got %v want %v", tc.name, got, tc.want)
		}
	}
}
