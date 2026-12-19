//go:build linux

package naive

import (
	"errors"
	"testing"

	"github.com/icecompany-tech/iceslab/apps/node/internal/core"
)

func TestReconcileUserResyncsNaiveAfterFailedReload(t *testing.T) {
	refuse := true
	cli := &fakeCLI{handler: func(_ string, _ []string) ([]byte, error) {
		if refuse {
			return nil, errors.New("synthetic refusal")
		}
		return nil, nil
	}}
	a, _ := newManagedTestAdapter(t, cli)
	u := core.User{UserID: "sample", Username: "sample", NaivePassword: "synthetic"}
	if err := a.AddUser(u); err == nil {
		t.Fatal("missing reload error")
	}
	// The legacy operation has already cached the new value. Strict delivery
	// runs the IO again and cannot acknowledge it while Caddy refuses it.
	if err := a.AddUser(u); err != nil {
		t.Fatal(err)
	}
	if err := a.SyncUserState(u.UserID); err == nil {
		t.Fatal("ignored reload failure")
	}
	refuse = false
	if err := a.SyncUserState(u.UserID); err != nil {
		t.Fatal(err)
	}
}
