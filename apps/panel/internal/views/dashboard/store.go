package dashboard

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/redis/go-redis/v9"
	"golang.org/x/sync/singleflight"

	catalog "github.com/icecompany-tech/iceslab/apps/panel/internal/catalog/contract/overview/sqlcgen"
	delivery "github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/contract/overview/sqlcgen"
	fleet "github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/contract/overview/sqlcgen"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
	meter "github.com/icecompany-tech/iceslab/apps/panel/internal/metering/contract/overview/sqlcgen"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/httpjson"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/system"
	subs "github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/contract/overview/sqlcgen"
)

const overviewCacheKey = "dashboard:overview:v1"

type Overview struct {
	db      *pgxpool.Pool
	cache   *redis.Client
	clock   kernel.Clock
	flights singleflight.Group
}

func NewOverview(db *pgxpool.Pool, cache *redis.Client, clock kernel.Clock) *Overview {
	return &Overview{db: db, cache: cache, clock: clock}
}

func (o *Overview) series(ctx context.Context, period string) (trafficSeries, error) {
	n, step := seriesWindow(period)
	end := o.clock.Now().UTC().Truncate(step)
	start := end.Add(-time.Duration(2*n) * step)
	q := meter.New(o.db)
	slots := []trafficSlot{}
	if period == "1h" {
		rows, err := q.MinuteSlots(ctx, meter.MinuteSlotsParams{Since: start, Until: end})
		if err != nil {
			return trafficSeries{}, fmt.Errorf("read minute slots: %w", err)
		}
		for _, r := range rows {
			slots = append(slots, trafficSlot{r.Slot, r.Bytes, false})
		}
	} else {
		rows, err := q.DaySlots(ctx, meter.DaySlotsParams{Since: start, Until: end})
		if err != nil {
			return trafficSeries{}, fmt.Errorf("read day slots: %w", err)
		}
		for _, r := range rows {
			slots = append(slots, trafficSlot{r.Slot, r.Bytes, r.Complete})
		}
	}
	return buildSeries(period, end, slots), nil
}

func (o *Overview) read(ctx context.Context) (map[string]json.RawMessage, error) {
	now := o.clock.Now().UTC()
	if o.cache != nil {
		if b, err := o.cache.Get(ctx, overviewCacheKey).Bytes(); err == nil {
			var out map[string]json.RawMessage
			if json.Unmarshal(b, &out) == nil && out != nil {
				return out, nil
			}
		}
	}
	hour := now.Truncate(time.Hour)
	result, err, _ := o.flights.Do(strconv.FormatInt(hour.Unix(), 10), func() (any, error) {
		data, err := o.compute(ctx, now)
		if err != nil {
			return nil, err
		}
		at := o.clock.Now()
		expires := at.Add(30 * time.Second)
		if limit := hour.Add(time.Hour); expires.After(limit) {
			expires = limit
		}
		if o.cache != nil && expires.After(at) {
			b, err := json.Marshal(data)
			if err != nil {
				return nil, fmt.Errorf("encode dashboard cache: %w", err)
			}
			// The Redis cache is best effort. PXAT prevents a delayed write crossing an hour boundary.
			_ = o.cache.SetArgs(ctx, overviewCacheKey, b, redis.SetArgs{ExpireAt: expires}).Err()
		}
		return data, nil
	})
	if err != nil {
		return nil, fmt.Errorf("read dashboard: %w", err)
	}
	return result.(map[string]json.RawMessage), nil
}

type nodeSummary struct {
	ID               uuid.UUID       `json:"id"`
	Name             string          `json:"name"`
	Address          string          `json:"address"`
	Protocol         string          `json:"protocol"`
	Status           string          `json:"status"`
	CountryCode      *string         `json:"countryCode"`
	LastStatusChange *string         `json:"lastStatusChange"`
	InboundCount     int64           `json:"inboundCount"`
	TodayBytes       float64         `json:"todayBytes"`
	Metrics          json.RawMessage `json:"metrics"`
}

type dashQueries struct {
	catalog  *catalog.Queries
	delivery *delivery.Queries
	fleet    *fleet.Queries
	meter    *meter.Queries
	subs     *subs.Queries
}

func (o *Overview) compute(ctx context.Context, now time.Time) (map[string]json.RawMessage, error) {
	// Resolve counts, protocol grants and deleted users from the same generation even when an operator edits a squad.
	tx, err := o.db.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return nil, fmt.Errorf("begin dashboard read: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	q := dashQueries{catalog.New(tx), delivery.New(tx), fleet.New(tx), meter.New(tx), subs.New(tx)}
	users, err := q.users(ctx, now)
	if err != nil {
		return nil, err
	}
	traffic, err := q.traffic(ctx, now)
	if err != nil {
		return nil, err
	}
	nodes, online, err := q.nodes(ctx, now.Truncate(24*time.Hour))
	if err != nil {
		return nil, err
	}
	protocols, inventory, err := q.inventory(ctx)
	if err != nil {
		return nil, err
	}
	top, events, err := q.activity(ctx, now)
	if err != nil {
		return nil, err
	}
	if err = tx.Commit(ctx); err != nil {
		return nil, fmt.Errorf("complete dashboard read: %w", err)
	}
	if err = o.nodeMetrics(ctx, nodes); err != nil {
		return nil, err
	}
	host, err := system.CollectHost(ctx)
	if err != nil {
		return nil, fmt.Errorf("collect dashboard host: %w", err)
	}
	sections := map[string]any{"users": users, "traffic": traffic, "system": map[string]int{"onlineNodeCount": online, "totalNodeCount": len(nodes)}, "inventory": inventory, "byProtocol": protocols, "topUsersToday": top, "recentEvents": events, "nodes": nodes, "host": host}
	out := make(map[string]json.RawMessage, len(sections))
	for k, v := range sections {
		encoded, e := json.Marshal(v)
		if e != nil {
			return nil, fmt.Errorf("encode dashboard %s: %w", k, e)
		}
		out[k] = encoded
	}
	return out, nil
}

func (o *Overview) nodeMetrics(ctx context.Context, nodes []nodeSummary) error {
	if len(nodes) == 0 {
		return nil
	}
	if o.cache == nil {
		return errors.New("node metrics cache unavailable")
	}
	keys := make([]string, len(nodes))
	for i, n := range nodes {
		keys[i] = "node:metrics:" + n.ID.String()
	}
	values, err := o.cache.MGet(ctx, keys...).Result()
	if err != nil {
		return fmt.Errorf("read node metrics: %w", err)
	}
	for i, raw := range values {
		if s, ok := raw.(string); ok && json.Valid([]byte(s)) {
			nodes[i].Metrics = json.RawMessage(s)
		}
	}
	return nil
}

func (q dashQueries) users(ctx context.Context, now time.Time) (map[string]any, error) {
	groups, err := q.subs.StatusCounts(ctx)
	if err != nil {
		return nil, fmt.Errorf("count user status: %w", err)
	}
	counts := map[string]int64{}
	var total int64
	for _, r := range groups {
		counts[r.Status] = r.Users
		total += r.Users
	}
	deleted, err := q.subs.DeletedIDs(ctx)
	if err != nil {
		return nil, fmt.Errorf("read deleted user IDs: %w", err)
	}
	if deleted == nil {
		deleted = []uuid.UUID{}
	}
	online, err := q.meter.Online(ctx, meter.OnlineParams{Cutoff: now.Add(-5 * time.Minute), Today: now.Truncate(24 * time.Hour), Week: now.AddDate(0, 0, -7), DeletedIds: deleted})
	if err != nil {
		return nil, fmt.Errorf("count online users: %w", err)
	}
	return map[string]any{"total": total, "byStatus": counts, "onlineNow": online.OnlineNow, "onlineToday": online.OnlineToday, "onlineThisWeek": online.OnlineThisWeek, "neverOnline": online.NeverOnline}, nil
}

func (q dashQueries) traffic(ctx context.Context, now time.Time) (map[string]any, error) {
	var p meter.PeriodTotalsParams
	for _, w := range overviewWindows(now) {
		p.Names = append(p.Names, w.name)
		p.Starts = append(p.Starts, w.since)
		end := w.until
		if end.IsZero() {
			end = w.since
		}
		p.Ends = append(p.Ends, end)
	}
	totals, err := q.meter.PeriodTotals(ctx, p)
	if err != nil {
		return nil, fmt.Errorf("sum usage periods: %w", err)
	}
	out := map[string]any{}
	for _, r := range totals {
		out[r.Name] = r.Bytes
	}
	hour := now.Truncate(time.Hour)
	rows, err := q.meter.Hours(ctx, hour.Add(-48*time.Hour))
	if err != nil {
		return nil, fmt.Errorf("read hourly traffic: %w", err)
	}
	last := []map[string]any{}
	recorded := map[int64]float64{}
	for _, r := range rows {
		if !r.Hour.Before(now.Add(-24 * time.Hour)) {
			last = append(last, map[string]any{"hour": httpjson.ISO(r.Hour), "bytes": r.Bytes})
		}
		if r.Hour.Before(hour) {
			recorded[r.Hour.UnixMilli()] = r.Bytes
		}
	}
	out["last24hHourly"] = last
	if len(recorded) > 0 {
		points := make([]map[string]any, 24)
		for i := range points {
			at := hour.Add(time.Duration(i-24) * time.Hour)
			point := map[string]any{"hour": httpjson.ISO(at), "bytes": nil, "previousBytes": nil}
			if b, ok := recorded[at.UnixMilli()]; ok {
				point["bytes"] = b
			}
			if b, ok := recorded[at.Add(-24*time.Hour).UnixMilli()]; ok {
				point["previousBytes"] = b
			}
			points[i] = point
		}
		out["recordedUtc24h"] = points
	}
	today := now.Truncate(24 * time.Hour)
	days, err := q.meter.CompletedDays(ctx, meter.CompletedDaysParams{FirstDate: dbDate(today.AddDate(0, 0, -60)), LastDate: dbDate(today)})
	if err != nil {
		return nil, fmt.Errorf("read finalized traffic: %w", err)
	}
	if completed := completedTraffic(today, days); len(completed) > 0 {
		out["completedUtc30d"] = completed
	}
	return out, nil
}

func dbDate(day time.Time) pgtype.Date { return pgtype.Date{Time: day, Valid: true} }

func (q dashQueries) nodes(ctx context.Context, today time.Time) ([]nodeSummary, int, error) {
	ns, err := q.fleet.Nodes(ctx)
	if err != nil {
		return nil, 0, fmt.Errorf("read fleet: %w", err)
	}
	bindings, err := q.catalog.BindingCounts(ctx)
	if err != nil {
		return nil, 0, fmt.Errorf("count bindings: %w", err)
	}
	usage, err := q.meter.TodayByNode(ctx, today)
	if err != nil {
		return nil, 0, fmt.Errorf("read node usage: %w", err)
	}
	counts := map[uuid.UUID]int64{}
	for _, r := range bindings {
		counts[r.NodeID] = r.Inbounds
	}
	bytes := map[uuid.UUID]float64{}
	for _, r := range usage {
		bytes[r.NodeID] = r.Bytes
	}
	nodes := make([]nodeSummary, len(ns))
	online := 0
	for i, n := range ns {
		row := nodeSummary{ID: n.ID, Name: n.Name, Address: n.Address, Status: n.Status, Protocol: n.Protocol, CountryCode: n.CountryCode, InboundCount: counts[n.ID], TodayBytes: bytes[n.ID]}
		if n.LastStatusChange != nil {
			row.LastStatusChange = new(httpjson.ISO(*n.LastStatusChange))
		}
		if n.Status == "online" {
			online++
		}
		nodes[i] = row
	}
	return nodes, online, nil
}

func (q dashQueries) inventory(ctx context.Context) ([]protocolCount, map[string]int64, error) {
	profiles, err := q.catalog.Profiles(ctx)
	if err != nil {
		return nil, nil, fmt.Errorf("read profiles: %w", err)
	}
	protocols := []protocolCount{}
	indices := map[string]int{}
	p := subs.ProtocolUsersParams{Profiles: []uuid.UUID{}, Protocols: []string{}}
	for _, profile := range profiles {
		i, ok := indices[profile.Protocol]
		if !ok {
			i = len(protocols)
			indices[profile.Protocol] = i
			protocols = append(protocols, protocolCount{Protocol: profile.Protocol})
		}
		protocols[i].InboundCount++
		if profile.Enabled {
			p.Profiles = append(p.Profiles, profile.ID)
			p.Protocols = append(p.Protocols, profile.Protocol)
		}
	}
	counts, err := q.subs.ProtocolUsers(ctx, p)
	if err != nil {
		return nil, nil, fmt.Errorf("count protocol grants: %w", err)
	}
	for _, r := range counts {
		protocols[indices[r.Protocol]].EnabledUserCount = r.Users
	}
	hosts, err := q.catalog.HostCount(ctx)
	if err != nil {
		return nil, nil, fmt.Errorf("count hosts: %w", err)
	}
	squads, err := q.subs.SquadCount(ctx)
	if err != nil {
		return nil, nil, fmt.Errorf("count squads: %w", err)
	}
	return protocols, map[string]int64{"profileCount": int64(len(profiles)), "squadCount": squads, "hostCount": hosts}, nil
}

type protocolCount struct {
	Protocol         string `json:"protocol"`
	InboundCount     int64  `json:"inboundCount"`
	EnabledUserCount int64  `json:"enabledUserCount"`
}

func (q dashQueries) activity(ctx context.Context, now time.Time) ([]map[string]any, []map[string]any, error) {
	top, err := q.meter.TopUsers(ctx, dbDate(now))
	if err != nil {
		return nil, nil, fmt.Errorf("read top users: %w", err)
	}
	events, err := q.delivery.RecentEvents(ctx)
	if err != nil {
		return nil, nil, fmt.Errorf("read subscription events: %w", err)
	}
	ids := make([]uuid.UUID, 0, len(top)+len(events))
	for _, r := range top {
		ids = append(ids, r.UserID)
	}
	for _, r := range events {
		ids = append(ids, r.UserID)
	}
	users, err := q.subs.Usernames(ctx, ids)
	if err != nil {
		return nil, nil, fmt.Errorf("read activity users: %w", err)
	}
	names := map[uuid.UUID]string{}
	for _, r := range users {
		names[r.ID] = r.Username
	}
	tr := make([]map[string]any, len(top))
	for i, r := range top {
		name, ok := names[r.UserID]
		if !ok {
			name = "(deleted)"
		}
		tr[i] = map[string]any{"id": r.UserID, "username": name, "bytes": r.Bytes}
	}
	er := make([]map[string]any, len(events))
	for i, r := range events {
		var name *string
		if s, ok := names[r.UserID]; ok {
			name = &s
		}
		er[i] = map[string]any{"id": strconv.FormatInt(r.ID, 10), "userId": r.UserID, "eventType": r.EventType, "username": name, "createdAt": httpjson.ISO(r.CreatedAt)}
	}
	return tr, er, nil
}
