package contract

import (
	"context"
	"regexp"

	"github.com/google/uuid"
)

// Person is a user as a name xray keeps resolves to.
type Person struct {
	ID       uuid.UUID
	Username string
	Status   string
}

// People resolves the names xray knows users by.
type People struct{ store *store }

// ByXrayNames gives the user behind each name: an id for vless, vmess and trojan, a
// username for a socks or http door. Deleted users count; for a username a live one
// comes before a deleted one, then the newest (lingering.ts:62-87).
func (p *People) ByXrayNames(ctx context.Context, emails []string) (map[string]Person, error) {
	isID := regexp.MustCompile(`(?i)^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
	var ids []uuid.UUID
	var userNames []string
	for _, e := range emails {
		if isID.MatchString(e) {
			if id, err := uuid.Parse(e); err == nil {
				ids = append(ids, id)
			}
			continue
		}
		userNames = append(userNames, e)
	}
	return p.store.byXrayNames(ctx, ids, userNames)
}
