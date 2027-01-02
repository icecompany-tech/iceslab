package hysteria

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/icecompany-tech/iceslab/apps/node/internal/core"
)

func TestRemoveUserRejectsTheOldAuthPassword(t *testing.T) {
	a := newTestAdapter(t)
	if err := a.AddUser(core.User{UserID: "u-reconcile", HysteriaPassword: "old-password"}); err != nil {
		t.Fatal(err)
	}

	allowed := httptest.NewRecorder()
	a.handleAuthCallback(allowed, httptest.NewRequest(http.MethodPost, "/auth", strings.NewReader(`{"addr":"127.0.0.1:1","auth":"old-password","tx":0}`)))
	var accepted AuthResponse
	if err := json.NewDecoder(allowed.Body).Decode(&accepted); err != nil {
		t.Fatal(err)
	}
	if allowed.Code != http.StatusOK || !accepted.OK || accepted.ID != "u-reconcile" {
		t.Fatalf("before removal: status=%d", allowed.Code)
	}

	if err := a.RemoveUser("u-reconcile"); err != nil {
		t.Fatal(err)
	}
	removed := httptest.NewRecorder()
	a.handleAuthCallback(removed, httptest.NewRequest(http.MethodPost, "/auth", strings.NewReader(`{"addr":"127.0.0.1:1","auth":"old-password","tx":0}`)))
	var rejected AuthResponse
	if err := json.NewDecoder(removed.Body).Decode(&rejected); err != nil {
		t.Fatal(err)
	}
	if removed.Code != http.StatusOK || rejected.OK {
		t.Fatalf("after removal: status=%d", removed.Code)
	}
}
