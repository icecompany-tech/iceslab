// Package users holds the subscribers: the roster, one user, their traffic by day and
// the lookups by natural key. Here the reads; the writes come with slice 3. What a
// user is served (their delivery) reads Delivery above and lives in views.
package users

import (
	"context"
	"encoding/json"
	"fmt"
	"math/big"
	"strconv"
	"time"

	"github.com/google/uuid"

	fleet "github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/contract"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
	metering "github.com/icecompany-tech/iceslab/apps/panel/internal/metering/contract"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/httpjson"
)

// User is one user as the admin API gives it (users.mapper.ts:19-79): no
// credentials, bytes as JavaScript numbers, the telegram id as a string.
type User struct {
	ID                    uuid.UUID   `json:"id"`
	ShortID               string      `json:"shortId"`
	Username              string      `json:"username"`
	Status                string      `json:"status"`
	ExpireAt              *string     `json:"expireAt"`
	TrafficLimitBytes     *float64    `json:"trafficLimitBytes"`
	TrafficUsedBytes      float64     `json:"trafficUsedBytes"`
	LifetimeTrafficBytes  float64     `json:"lifetimeTrafficBytes"`
	TrafficLimitStrategy  string      `json:"trafficLimitStrategy"`
	LastTrafficResetAt    *string     `json:"lastTrafficResetAt"`
	LastOnlineAt          *string     `json:"lastOnlineAt"`
	FirstConnectedAt      *string     `json:"firstConnectedAt"`
	LastConnectedNodeID   *uuid.UUID  `json:"lastConnectedNodeId"`
	LastConnectedNodeName *string     `json:"lastConnectedNodeName"`
	SubscriptionToken     string      `json:"subscriptionToken"`
	SubRevokedAt          *string     `json:"subRevokedAt"`
	HwidDeviceLimit       *int32      `json:"hwidDeviceLimit"`
	RoutingPreset         *string     `json:"routingPreset"`
	CustomRoutingPresetID *uuid.UUID  `json:"customRoutingPresetId"`
	Description           *string     `json:"description"`
	Tag                   *string     `json:"tag"`
	TelegramID            *string     `json:"telegramId"`
	Email                 *string     `json:"email"`
	EnabledProtocols      []string    `json:"enabledProtocols"`
	GroupIDs              []uuid.UUID `json:"groupIds"`
	CreatedAt             string      `json:"createdAt"`
	UpdatedAt             string      `json:"updatedAt"`
}

// LiveAfter is a node where the user, taken off, still holds connections (A-218).
type LiveAfter struct {
	NodeID     uuid.UUID `json:"nodeId"`
	NodeName   string    `json:"nodeName"`
	Sessions   int       `json:"sessions"`
	ObservedAt string    `json:"observedAt"`
}

// Card is one user with the nodes they linger on.
type Card struct {
	User
	LiveAfterRemoval []LiveAfter `json:"liveAfterRemoval"`
}

// Page is one page of the roster.
type Page struct {
	Users []User `json:"users"`
	Total int    `json:"total"`
	Page  int64  `json:"page"`
	Limit int    `json:"limit"`
}

// Found is the answer of a lookup that may match several people.
type Found struct {
	Users []User `json:"users"`
	Total int    `json:"total"`
}

// UsageDay is one day of traffic, of one node when asked by node.
type UsageDay struct {
	Date     string     `json:"date"`
	NodeID   *uuid.UUID `json:"nodeId,omitempty"`
	BytesIn  string     `json:"bytesIn"`
	BytesOut string     `json:"bytesOut"`
}

// Usage is a user's traffic over a window, bytes as strings: a month passes 2^53.
type Usage struct {
	UserID        string     `json:"userId"`
	Start         string     `json:"start"`
	End           string     `json:"end"`
	TotalBytesIn  string     `json:"totalBytesIn"`
	TotalBytesOut string     `json:"totalBytesOut"`
	Days          []UsageDay `json:"days"`
}

// Row is a user row.
type Row struct {
	ID                    uuid.UUID
	ShortID               string
	Username              string
	Status                string
	ExpireAt              *time.Time
	TrafficLimitBytes     *int64
	TrafficLimitStrategy  string
	SubscriptionToken     string
	SubRevokedAt          *time.Time
	HwidDeviceLimit       *int32
	RoutingPreset         *string
	CustomRoutingPresetID *uuid.UUID
	Description           *string
	Tag                   *string
	TelegramID            *int64
	Email                 *string
	EnabledProtocols      []byte
	CreatedAt             time.Time
	UpdatedAt             time.Time
}

// Filter is a roster request, already read. Nil asks nothing.
type Filter struct {
	Page                        int64
	Limit                       int
	Status, Tag, Search         *string
	GroupID, NodeID             *uuid.UUID
	HasTag, RoutingSet          *bool
	RoutingPreset               *string
	SearchTelegram              *int64
	Online                      string // online, offline, never or ""
	NoNode                      bool
	UsedOver, UsedUnder         *int64
	FirstAfter, FirstBefore     *time.Time
	ExpiresAfter, ExpiresBefore *time.Time
	HasExpiry, Limited          *bool
	DeviceLimit                 *string
	TelegramLinked, EmailSet    *bool
	Revoked                     *bool
	CreatedAfter, CreatedBefore *time.Time
	OnlineSince, OfflineBefore  *time.Time
	Sort, Order                 string
}

// Where is a lookup by one natural key.
type Where struct {
	ID         *uuid.UUID
	Username   *string
	Token      *string
	Email      *string
	TelegramID *int64
}

// Codes of the refusals.
const (
	CodeNotFound     = "NOT_FOUND"
	CodeUserNotFound = "USER_NOT_FOUND"
)

// onlineWindow is ONLINE_WINDOW_MS (packages/shared/src/presence.ts:20).
const onlineWindow = 5 * time.Minute

// usageWindow is the default window of /usage: the last 30 days, both ends included.
const usageWindow = 29 * 24 * time.Hour

type store interface {
	page(ctx context.Context, f Filter) ([]Row, int, error)
	where(ctx context.Context, w Where) ([]Row, error)
	groups(ctx context.Context, users []uuid.UUID) (map[uuid.UUID][]uuid.UUID, error)
	tags(ctx context.Context) ([]string, error)
}

type nodeNames interface {
	Names(ctx context.Context, ids []uuid.UUID) (map[uuid.UUID]string, error)
}

// NodeNamesFunc supplies display names for a user's last connected node.
type NodeNamesFunc func(context.Context, []uuid.UUID) (map[uuid.UUID]string, error)

func (lookup NodeNamesFunc) Names(ctx context.Context, ids []uuid.UUID) (map[uuid.UUID]string, error) {
	return lookup(ctx, ids)
}

type presence interface {
	LiveNodes(ctx context.Context) ([]fleet.LiveNode, error)
	Lingering(ctx context.Context, ids []uuid.UUID) (map[uuid.UUID]fleet.Lingering, error)
}

type traffic interface {
	Of(ctx context.Context, users []uuid.UUID) (map[uuid.UUID]metering.Traffic, error)
}

type usage interface {
	Days(ctx context.Context, user uuid.UUID, start, end string) ([]metering.UsageDay, error)
}

// HTTPReader assembles the roster, individual user cards and traffic usage for the API.
type HTTPReader struct {
	store    store
	nodes    nodeNames
	presence presence
	traffic  traffic
	usage    usage
	clock    kernel.Clock
}

// New builds the reader.
func New(s store, n nodeNames, p presence, t traffic, u usage, c kernel.Clock) *HTTPReader {
	return &HTTPReader{store: s, nodes: n, presence: p, traffic: t, usage: u, clock: c}
}

// List gives a page of the roster, by the sort asked and then by id.
func (r *HTTPReader) List(ctx context.Context, f Filter) (Page, error) {
	since := r.clock.Now().Truncate(time.Millisecond).Add(-onlineWindow)
	switch f.Online {
	case "online":
		f.OnlineSince = &since
	case "offline":
		f.OfflineBefore = &since
	}
	rows, total, err := r.store.page(ctx, f)
	if err != nil {
		return Page{}, err
	}
	users, err := r.public(ctx, rows, true)
	if err != nil {
		return Page{}, err
	}
	return Page{Users: users, Total: total, Page: f.Page, Limit: f.Limit}, nil
}

// Tags gives the tags in use, in the base's order.
func (r *HTTPReader) Tags(ctx context.Context) ([]string, error) { return r.store.tags(ctx) }

// Get gives one user with the nodes they linger on.
func (r *HTTPReader) Get(ctx context.Context, id uuid.UUID) (Card, error) {
	rows, err := r.store.where(ctx, Where{ID: &id})
	if err != nil {
		return Card{}, err
	}
	if len(rows) == 0 {
		return Card{}, &kernel.Refusal{Code: CodeNotFound, Message: fmt.Sprintf("User %s not found", id)}
	}
	users, err := r.public(ctx, rows[:1], true)
	if err != nil {
		return Card{}, err
	}
	live, err := r.liveAfterRemoval(ctx, users[0])
	if err != nil {
		return Card{}, err
	}
	return Card{User: users[0], LiveAfterRemoval: live}, nil
}

// FindMany gives every live user with the key, oldest first, without squads.
func (r *HTTPReader) FindMany(ctx context.Context, w Where) (Found, error) {
	rows, err := r.store.where(ctx, w)
	if err != nil {
		return Found{}, err
	}
	users, err := r.public(ctx, rows, false)
	if err != nil {
		return Found{}, err
	}
	return Found{Users: users, Total: len(users)}, nil
}

// FindOne gives the live user with the key, without squads.
func (r *HTTPReader) FindOne(ctx context.Context, w Where) (User, error) {
	rows, err := r.store.where(ctx, w)
	if err != nil {
		return User{}, err
	}
	if len(rows) == 0 {
		return User{}, &kernel.Refusal{Code: CodeUserNotFound}
	}
	users, err := r.public(ctx, rows[:1], false)
	if err != nil {
		return User{}, err
	}
	return users[0], nil
}

// Usage gives a user's traffic by day between start and end, "" for the default:
// the 30 days up to now. byNode splits each day by node (users.routes.ts:298-367).
func (r *HTTPReader) Usage(ctx context.Context, id uuid.UUID, start, end string, byNode bool) (Usage, error) {
	rows, err := r.store.where(ctx, Where{ID: &id})
	if err != nil {
		return Usage{}, err
	}
	if len(rows) == 0 {
		return Usage{}, &kernel.Refusal{Code: CodeUserNotFound}
	}
	endAt := r.clock.Now()
	if end != "" {
		endAt, _ = time.Parse(time.DateOnly, end)
	}
	startAt := endAt.Add(-usageWindow)
	if start != "" {
		startAt, _ = time.Parse(time.DateOnly, start)
	}
	from, to := startAt.UTC().Format(time.DateOnly), endAt.UTC().Format(time.DateOnly)
	days, err := r.usage.Days(ctx, id, from, to)
	if err != nil {
		return Usage{}, fmt.Errorf("usage: %w", err)
	}
	type bucket struct {
		day     UsageDay
		in, out big.Int
	}
	var order []string
	buckets := map[string]*bucket{}
	for _, d := range days {
		key := d.Day
		if byNode {
			key += "|" + d.NodeID.String()
		}
		b, ok := buckets[key]
		if !ok {
			b = &bucket{day: UsageDay{Date: d.Day}}
			if byNode {
				node := d.NodeID
				b.day.NodeID = &node
			}
			buckets[key] = b
			order = append(order, key)
		}
		b.in.Add(&b.in, big.NewInt(d.BytesIn))
		b.out.Add(&b.out, big.NewInt(d.BytesOut))
	}
	out := Usage{UserID: id.String(), Start: from, End: to, Days: make([]UsageDay, 0, len(order))}
	var totalIn, totalOut big.Int
	for _, key := range order {
		b := buckets[key]
		totalIn.Add(&totalIn, &b.in)
		totalOut.Add(&totalOut, &b.out)
		b.day.BytesIn, b.day.BytesOut = b.in.String(), b.out.String()
		out.Days = append(out.Days, b.day)
	}
	out.TotalBytesIn, out.TotalBytesOut = totalIn.String(), totalOut.String()
	return out, nil
}

func (r *HTTPReader) liveAfterRemoval(ctx context.Context, u User) ([]LiveAfter, error) {
	nodes, err := r.presence.LiveNodes(ctx)
	if err != nil {
		return nil, fmt.Errorf("live nodes: %w", err)
	}
	ids := make([]uuid.UUID, 0, len(nodes))
	for _, n := range nodes {
		ids = append(ids, n.ID)
	}
	stored, err := r.presence.Lingering(ctx, ids)
	if err != nil {
		return nil, fmt.Errorf("lingering: %w", err)
	}
	out := []LiveAfter{}
	for _, n := range nodes {
		s, ok := stored[n.ID]
		if !ok {
			continue
		}
		sessions := 0
		for _, l := range s.Users {
			if l.Email == u.ID.String() || l.Email == u.Username {
				sessions += l.Sessions
			}
		}
		if sessions > 0 {
			out = append(out, LiveAfter{NodeID: n.ID, NodeName: n.Name, Sessions: sessions, ObservedAt: s.ObservedAt})
		}
	}
	return out, nil
}

func (r *HTTPReader) public(ctx context.Context, rows []Row, withGroups bool) ([]User, error) {
	if len(rows) == 0 {
		return []User{}, nil
	}
	ids := make([]uuid.UUID, 0, len(rows))
	for _, row := range rows {
		ids = append(ids, row.ID)
	}
	traffic, err := r.traffic.Of(ctx, ids)
	if err != nil {
		return nil, fmt.Errorf("traffic: %w", err)
	}
	var nodeIDs []uuid.UUID
	for _, t := range traffic {
		if t.LastNodeID != nil {
			nodeIDs = append(nodeIDs, *t.LastNodeID)
		}
	}
	groups := map[uuid.UUID][]uuid.UUID{}
	if withGroups {
		if groups, err = r.store.groups(ctx, ids); err != nil {
			return nil, err
		}
	}
	names, err := r.nodes.Names(ctx, nodeIDs)
	if err != nil {
		return nil, fmt.Errorf("node names: %w", err)
	}
	out := make([]User, 0, len(rows))
	for _, row := range rows {
		t, has := traffic[row.ID]
		var tp *metering.Traffic
		if has {
			tp = &t
		}
		out = append(out, publicOf(row, tp, groups[row.ID], names))
	}
	return out, nil
}

func publicOf(r Row, t *metering.Traffic, groups []uuid.UUID, names map[uuid.UUID]string) User {
	u := User{
		ID: r.ID, ShortID: r.ShortID, Username: r.Username, Status: r.Status, ExpireAt: iso(r.ExpireAt),
		TrafficLimitStrategy: r.TrafficLimitStrategy, SubscriptionToken: r.SubscriptionToken,
		SubRevokedAt: iso(r.SubRevokedAt), HwidDeviceLimit: r.HwidDeviceLimit, RoutingPreset: r.RoutingPreset,
		CustomRoutingPresetID: r.CustomRoutingPresetID, Description: r.Description, Tag: r.Tag, Email: r.Email,
		EnabledProtocols: enabledProtocols(r.EnabledProtocols), GroupIDs: groups,
		CreatedAt: httpjson.ISO(r.CreatedAt), UpdatedAt: httpjson.ISO(r.UpdatedAt),
	}
	if u.GroupIDs == nil {
		u.GroupIDs = []uuid.UUID{}
	}
	if r.TrafficLimitBytes != nil {
		// Number(bigint): past 2^53 JavaScript rounds, and so does this.
		v := float64(*r.TrafficLimitBytes)
		u.TrafficLimitBytes = &v
	}
	if r.TelegramID != nil {
		v := strconv.FormatInt(*r.TelegramID, 10)
		u.TelegramID = &v
	}
	if t != nil {
		u.TrafficUsedBytes = float64(t.UsedBytes)
		u.LifetimeTrafficBytes = float64(t.LifetimeBytes)
		u.LastTrafficResetAt, u.LastOnlineAt = iso(t.LastResetAt), iso(t.OnlineAt)
		u.FirstConnectedAt, u.LastConnectedNodeID = iso(t.FirstConnectedAt), t.LastNodeID
		if t.LastNodeID != nil {
			if name, ok := names[*t.LastNodeID]; ok {
				u.LastConnectedNodeName = &name
			}
		}
	}
	return u
}

// enabledProtocols is parseEnabledProtocols: the strings of a stored array, or
// hysteria when the value is not one (users.mapper.ts:146-149).
func enabledProtocols(raw []byte) []string {
	var v any
	_ = json.Unmarshal(raw, &v) // a value that does not parse is not an array
	list, ok := v.([]any)
	if !ok {
		return []string{"hysteria"}
	}
	out := []string{}
	for _, x := range list {
		if s, ok := x.(string); ok {
			out = append(out, s)
		}
	}
	return out
}

func iso(t *time.Time) *string {
	if t == nil {
		return nil
	}
	s := httpjson.ISO(*t)
	return &s
}
