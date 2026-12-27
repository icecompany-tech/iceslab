package xray

import (
	"bytes"
	"errors"
	"testing"
)

func TestPersonalSourceHandoffAddsOnlyTheReleasedAlternateScope(t *testing.T) {
	const first = "aaaaaaaa-0000-4000-8000-000000000001"
	const alternate = "aaaaaaaa-0000-4000-8000-000000000002"
	const earlier = "aaaaaaaa-0000-4000-8000-000000000003"
	a := multiAdapter(t)
	for i, id := range []string{first, alternate, earlier} {
		if err := a.ApplyIdentifiedInbound(id, 25441+i, []byte(`{"security":"none","subprotocol":"vless"}`)); err != nil {
			t.Fatal(err)
		}
	}
	if err := a.addUserOnSource(sourceTestUser, first, sourceTestIP, sourceTestAssigned); err != nil {
		t.Fatal(err)
	}
	blocked := []string{first, earlier}
	if err := a.AddUserOnAfterPersonalSource(sourceTestUser, []string{alternate}, blocked); !errors.Is(err, errSourceScope) {
		t.Fatal("an active personal grant was replaced by an ordinary grant")
	}
	if err := a.RemoveUser(sourceTestUser.UserID); err != nil {
		t.Fatal(err)
	}
	for _, invalid := range [][]string{nil, {first}, {alternate, earlier}} {
		if err := a.AddUserOnAfterPersonalSource(sourceTestUser, invalid, blocked); !errors.Is(err, errSourceScope) {
			t.Fatal("release permitted an empty or historical binding scope")
		}
	}
	if err := a.AddUserOnAfterPersonalSource(sourceTestUser, []string{alternate}, blocked); err != nil {
		t.Fatal(err)
	}
	if err := a.AddUserOn(sourceTestUser, []string{first}); !errors.Is(err, errSourceScope) {
		t.Fatal("an ordinary add bypassed the in-memory replay fence")
	}
	a.mu.Lock()
	user := a.users[sourceTestUser.UserID]
	a.mu.Unlock()
	config := readSourceConfig(t, a)
	if user.Inbounds != alternate || user.SourceIPv4 != "" || bytes.Contains(config, []byte(sourceTestIP)) ||
		!bytes.Contains(config, []byte(sourceTestUser.XrayUUID)) {
		t.Fatal("handoff did not replace the private drawing with exactly the alternate membership")
	}
}
