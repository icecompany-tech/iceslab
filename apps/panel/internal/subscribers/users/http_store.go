package users

import (
	"context"
	"fmt"

	"github.com/google/uuid"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/httpjson"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/users/sqlcgen"
)

// DBStore reads the users from the base.
type DBStore struct{ queries *sqlcgen.Queries }

// NewDBStore reads through a pool or transaction.
func NewDBStore(db sqlcgen.DBTX) *DBStore { return &DBStore{queries: sqlcgen.New(db)} }

func (s *DBStore) page(ctx context.Context, f Filter) ([]Row, int, error) {
	p := sqlcgen.UserPageParams{
		Status: f.Status, GroupID: f.GroupID, Tag: f.Tag, HasTag: f.HasTag, RoutingSet: f.RoutingSet,
		RoutingPreset: f.RoutingPreset, Search: f.Search, SearchTelegram: f.SearchTelegram,
		OnlineSince: f.OnlineSince, OfflineBefore: f.OfflineBefore, NeverOnline: f.Online == "never",
		NoNode: f.NoNode, NodeID: f.NodeID, UsedOver: f.UsedOver, UsedUnder: f.UsedUnder,
		FirstAfter: f.FirstAfter, FirstBefore: f.FirstBefore, ExpiresAfter: f.ExpiresAfter,
		ExpiresBefore: f.ExpiresBefore, HasExpiry: f.HasExpiry, Limited: f.Limited, DeviceLimit: f.DeviceLimit,
		TelegramLinked: f.TelegramLinked, EmailSet: f.EmailSet, Revoked: f.Revoked,
		CreatedAfter: f.CreatedAfter, CreatedBefore: f.CreatedBefore,
		SortKey: f.Sort, SortDir: f.Order,
		PageOffset: httpjson.PrismaPageOffset(f.Page, f.Limit), PageLimit: int32(f.Limit),
	}
	rows, err := s.queries.UserPage(ctx, p)
	if err != nil {
		return nil, 0, fmt.Errorf("user page: %w", err)
	}
	total, err := s.queries.UserCount(ctx, sqlcgen.UserCountParams{
		Status: p.Status, GroupID: p.GroupID, Tag: p.Tag, HasTag: p.HasTag, RoutingSet: p.RoutingSet,
		RoutingPreset: p.RoutingPreset, Search: p.Search, SearchTelegram: p.SearchTelegram,
		OnlineSince: p.OnlineSince, OfflineBefore: p.OfflineBefore, NeverOnline: p.NeverOnline, NoNode: p.NoNode,
		NodeID: p.NodeID, UsedOver: p.UsedOver, UsedUnder: p.UsedUnder, FirstAfter: p.FirstAfter,
		FirstBefore: p.FirstBefore, ExpiresAfter: p.ExpiresAfter, ExpiresBefore: p.ExpiresBefore,
		HasExpiry: p.HasExpiry, Limited: p.Limited, DeviceLimit: p.DeviceLimit, TelegramLinked: p.TelegramLinked,
		EmailSet: p.EmailSet, Revoked: p.Revoked, CreatedAfter: p.CreatedAfter, CreatedBefore: p.CreatedBefore,
	})
	if err != nil {
		return nil, 0, fmt.Errorf("user count: %w", err)
	}
	out := make([]Row, 0, len(rows))
	for _, r := range rows {
		out = append(out, Row(r))
	}
	return out, int(total), nil
}

func (s *DBStore) where(ctx context.Context, w Where) ([]Row, error) {
	rows, err := s.queries.UsersWhere(ctx, sqlcgen.UsersWhereParams{
		ID: w.ID, Username: w.Username, Token: w.Token, Email: w.Email, TelegramID: w.TelegramID,
	})
	if err != nil {
		return nil, fmt.Errorf("users: %w", err)
	}
	out := make([]Row, 0, len(rows))
	for _, r := range rows {
		out = append(out, Row(r))
	}
	return out, nil
}

func (s *DBStore) groups(ctx context.Context, users []uuid.UUID) (map[uuid.UUID][]uuid.UUID, error) {
	rows, err := s.queries.GroupsOfUsers(ctx, users)
	if err != nil {
		return nil, fmt.Errorf("groups of users: %w", err)
	}
	out := map[uuid.UUID][]uuid.UUID{}
	for _, r := range rows {
		out[r.UserID] = append(out[r.UserID], r.GroupID)
	}
	return out, nil
}

func (s *DBStore) tags(ctx context.Context) ([]string, error) {
	tags, err := s.queries.UserTags(ctx)
	if err != nil {
		return nil, fmt.Errorf("user tags: %w", err)
	}
	if tags == nil {
		tags = []string{}
	}
	return tags, nil
}
