package singbox

import (
	"strings"

	"github.com/icecompany-tech/iceslab/apps/node/internal/core"
)

// SetUserAccess is the synchronous version of a user update. The panel may
// acknowledge this revision only once the running process has the new roster.
func (a *Adapter) SetUserAccess(user core.User, ids []string, recover bool) error {
	a.mu.Lock()
	previous, found := a.users[user.UserID]
	var before, after *userEntry
	if found {
		before = &previous
	}
	if len(ids) == 0 {
		if !found && !recover {
			a.mu.Unlock()
			return nil
		}
		delete(a.users, user.UserID)
	} else {
		uuid, password := a.credsFor(user)
		next := userEntry{UUID: uuid, Password: password, Username: user.Username, Inbounds: strings.Join(ids, ",")}
		if found && previous == next && !recover {
			a.mu.Unlock()
			return nil
		}
		a.users[user.UserID] = next
		after = &next
	}
	held := len(a.inbounds) > 0
	a.mu.Unlock()
	if !held {
		return nil
	}
	if !recover && a.ssmOn() && a.ssmChange(user.UserID, before, after) {
		return nil
	}
	return a.regenerateAndRestart()
}
