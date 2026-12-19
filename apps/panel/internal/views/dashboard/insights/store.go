package insights

import (
	"context"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	catalog "github.com/icecompany-tech/iceslab/apps/panel/internal/catalog/contract"
	history "github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/contract/insights/sqlcgen"
	fleet "github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/contract"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/httpjson"
	subs "github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/contract"
	sr "github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/contract/insights/sqlcgen"
)

type Reader struct {
	db    *pgxpool.Pool
	clock kernel.Clock
	rules []familyRule
}

func New(db *pgxpool.Pool, clock kernel.Clock) *Reader {
	return &Reader{db: db, clock: clock, rules: familyRules()}
}
func (r *Reader) summary(ctx context.Context, days int) (summary, error) {
	out := summary{WindowDays: days}
	err := pgx.BeginTxFunc(ctx, r.db, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		since := r.clock.Now().UTC().AddDate(0, 0, -days)
		q := history.New(tx)
		rows, err := q.RequestAgents(ctx, since)
		if err != nil {
			return fmt.Errorf("read request clients: %w", err)
		}
		byClient := []clientCount{}
		index := map[string]int{}
		for _, row := range rows {
			k := family(row.UserAgent, r.rules)
			i, ok := index[k]
			if !ok {
				i = len(byClient)
				index[k] = i
				byClient = append(byClient, clientCount{Client: k})
			}
			byClient[i].Count += row.Requests
			out.SubRequests.Total += row.Requests
		}
		sortClients(byClient)
		out.SubRequests.ByClient = byClient
		n, err := q.DistinctRequestUsers(ctx, since)
		if err != nil {
			return fmt.Errorf("count request subjects: %w", err)
		}
		out.SubRequests.UniqueUsers = n
		hours, err := q.RequestHours(ctx, since)
		if err != nil {
			return fmt.Errorf("count UTC request hours: %w", err)
		}
		for _, h := range hours {
			out.SubRequests.ByHourUTC[h.HourUtc] = h.Requests
		}
		devices, err := sr.New(tx).DeviceCounts(ctx)
		if err != nil {
			return fmt.Errorf("count recorded devices: %w", err)
		}
		out.HWID.Distribution = make([]deviceBucket, 5)
		for i := range out.HWID.Distribution {
			out.HWID.Distribution[i].Bucket = strconv.Itoa(i + 1)
		}
		out.HWID.Distribution[4].Bucket = "5+"
		for _, d := range devices {
			out.HWID.TotalDevices += d.Devices
			out.HWID.UsersWithDevices += d.Users
			out.HWID.AtOrOverLimit += d.CappedUsers
			out.HWID.Distribution[d.Bucket-1].Users = d.Users
		}
		if out.HWID.UsersWithDevices > 0 {
			out.HWID.AvgDevicesPerUser = math.Round(float64(out.HWID.TotalDevices)/float64(out.HWID.UsersWithDevices)*100) / 100
		}
		return nil
	})
	if err != nil {
		return summary{}, fmt.Errorf("read insights: %w", err)
	}
	return out, nil
}

func (r *Reader) requests(ctx context.Context, f filter) (*requestList, error) {
	var out *requestList
	err := pgx.BeginTxFunc(ctx, r.db, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		q := history.New(tx)
		p := history.RequestListParams{Since: r.clock.Now().UTC().AddDate(0, 0, -f.days), Search: f.search, Client: f.client, Skip: int32(f.skip), Take: int32(f.take), UserIds: []uuid.UUID{}, UserNames: []string{}}
		for _, rule := range r.rules {
			p.Patterns = append(p.Patterns, strings.ReplaceAll(rule.pattern, `\b`, `\y`))
			p.Labels = append(p.Labels, rule.label)
		}
		var ids []uuid.UUID
		var changed *string
		if f.host == nil {
			requested, e := q.RequestedUserIDs(ctx, p.Since)
			if e != nil {
				return fmt.Errorf("read request users: %w", e)
			}
			ids = requested
		} else {
			hosts, e := catalog.NewHosts(tx).List(ctx, catalog.HostFilter{HostID: f.host})
			if e != nil {
				return fmt.Errorf("read history host: %w", e)
			}
			if len(hosts) == 0 {
				return nil
			}
			h := hosts[0]
			stamps, e := fleet.NewNodes(tx).LinkStamps(ctx, []uuid.UUID{h.NodeID})
			if e != nil {
				return fmt.Errorf("read node stamp: %w", e)
			}
			latest := h.LinkChangedAt
			for _, t := range []time.Time{h.BindingLinkChanged, h.ProfileLinkChanged, stamps[h.NodeID]} {
				if t.After(latest) {
					latest = t
				}
			}
			changed = new(httpjson.ISO(latest))
			reach, e := subs.NewReach(tx).OfHosts(ctx, []subs.HostRef{{HostID: h.ID, ProfileID: h.ProfileID}})
			if e != nil {
				return fmt.Errorf("read host audience: %w", e)
			}
			ids = reach[h.ID].ActiveUsers
		}
		users, e := sr.New(tx).LiveNames(ctx, ids)
		if e != nil {
			return fmt.Errorf("read request usernames: %w", e)
		}
		for _, u := range users {
			p.UserIds = append(p.UserIds, u.ID)
			p.UserNames = append(p.UserNames, u.Username)
		}
		data, e := q.RequestList(ctx, p)
		if e != nil {
			return fmt.Errorf("read filtered requests: %w", e)
		}
		out = &requestList{Rows: data.Rows, Total: data.Total, Users: data.Users, Clients: data.Clients, ByHourUTC: data.ByHourUtc, HostChangedAt: changed}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("read subscription requests: %w", err)
	}
	return out, nil
}
