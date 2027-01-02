package snapshot

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/netip"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/render"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/snapshot/sqlcgen"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/pgconv"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/contract"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/contract/productaccess"
	"github.com/jackc/pgx/v5/pgtype"
)

// DirectHost carries the binding identity used for access checks and only the
// advertised connection settings. User credentials are filled after authorization.
type DirectHost struct {
	AWG              *render.AWGProfile `json:"awg,omitempty"`
	Full             *FullHostOptions   `json:"full,omitempty"`
	ID               string             `json:"id"`
	ProfileID        string             `json:"profileId"`
	BindingID        string             `json:"bindingId,omitempty"`
	NodeID           string             `json:"nodeId,omitempty"`
	ChainGate        string             `json:"chainGate,omitempty"`
	CascadeID        string             `json:"cascadeId,omitempty"`
	RegionCode       string             `json:"regionCode,omitempty"`
	Weight           int                `json:"weight,omitempty"`
	Remark           string             `json:"remark,omitempty"`
	Kind             string             `json:"linkKind"`
	RawDisabled      bool               `json:"rawDisabled,omitempty"`
	PlainDisabled    bool               `json:"plainDisabled,omitempty"`
	Hidden           bool               `json:"hidden,omitempty"`
	UnreachableSince *time.Time         `json:"unreachableSince,omitempty"`
	// Optional projections keep the v1 unsupported marker for older readers.
	Hysteria    *render.HysteriaOptions    `json:"hysteria,omitempty"`
	Shadowsocks *render.ShadowsocksOptions `json:"shadowsocks,omitempty"`
	Extra       *render.ClientLinkOptions  `json:"extra,omitempty"`
	Link        render.RealityLink         `json:"link"`
}

func addressHost(address string) string {
	if strings.HasPrefix(address, "[") {
		if i := strings.IndexByte(address, ']'); i >= 0 {
			return address[:i+1]
		}
	} else if strings.Count(address, ":") == 1 {
		host, _, _ := strings.Cut(address, ":")
		return host
	}
	return address
}

func serverName(remark, node, country string) string {
	name := remark
	if name == "" || name == "Default" {
		name = node
	}
	if flag := countryFlag(country); flag != "" {
		return flag + " " + name
	}
	return name
}

func countryFlag(country string) string {
	code := strings.ToUpper(strings.TrimSpace(country))
	if len(code) != 2 || code[0] < 'A' || code[0] > 'Z' || code[1] < 'A' || code[1] > 'Z' {
		return ""
	}
	return string([]rune{0x1f1e6 + rune(code[0]-'A'), 0x1f1e6 + rune(code[1]-'A')})
}

// DirectSettings travels in the catalog header with the hosts it governs.
type DirectSettings struct {
	Public        *PublicSettings `json:"public,omitempty"`
	Page          *PageSettings   `json:"page,omitempty"`
	Full          *FullSettings   `json:"full,omitempty"`
	EntryPoolSize int             `json:"entryPoolSize"`
	PerNode       bool            `json:"perNode"`
}

// ReadDirectSettings mirrors getSubscriptionSettings: only finite JSON numbers
// count, truncated towards zero. A larger limit than any PostgreSQL row count
// used by the panel is equivalent to allowing the entire pool.
func ReadDirectSettings(ctx context.Context, db sqlcgen.DBTX) (*DirectSettings, error) {
	settings, err := readDirectBaseSettings(ctx, db)
	if err != nil {
		return nil, err
	}
	settings.Full, err = readFullSettings(ctx, sqlcgen.New(db))
	if err != nil {
		return nil, err
	}
	return settings, nil
}

// ReadPreviewSettings reads the settings used by the synthetic page without
// entering the subscriber, configuration or routing projections.
func ReadPreviewSettings(ctx context.Context, db sqlcgen.DBTX) (*PublicSettings, *PageSettings, error) {
	row, err := sqlcgen.New(db).DirectSettings(ctx)
	if err != nil {
		return nil, nil, fmt.Errorf("preview page settings: %w", err)
	}
	return publicSettings(row.PublicHeaders), pageSettings(row.PageSettings), nil
}

func readDirectBaseSettings(ctx context.Context, db sqlcgen.DBTX) (*DirectSettings, error) {
	row, err := sqlcgen.New(db).DirectSettings(ctx)
	if err != nil {
		return nil, fmt.Errorf("direct host settings: %w", err)
	}
	settings := &DirectSettings{
		PerNode: row.PerNode,
		Public:  publicSettings(row.PublicHeaders),
		Page:    pageSettings(row.PageSettings),
	}
	var value float64
	if err := json.Unmarshal(row.PoolSize, &value); err == nil && value > 0 {
		settings.EntryPoolSize = int(math.Min(value, math.MaxInt32))
	}
	return settings, nil
}

// ReadDirectHosts shares the transaction used for users and grants. Rows for
// unsupported endpoints remain as markers so the renderer cannot claim a partial
// subscription is a complete raw result.
func ReadDirectHosts(ctx context.Context, db sqlcgen.DBTX) ([]DirectHost, error) {
	return readDirectHosts(ctx, db, pgtype.UUID{})
}
func readDirectHosts(ctx context.Context, db sqlcgen.DBTX, userID pgtype.UUID) ([]DirectHost, error) {
	rows, err := sqlcgen.New(db).DirectCandidates(ctx, userID)
	if err != nil {
		return nil, fmt.Errorf("direct host candidates: %w", err)
	}
	out := make([]DirectHost, 0, len(rows))
	for _, r := range rows {
		h := DirectHost{ID: pgconv.UUID(r.ID), ProfileID: pgconv.UUID(r.ProfileID), Kind: "unsupported", RawDisabled: r.RawDisabled, PlainDisabled: r.PlainDisabled, Hidden: r.IsHidden}
		h.BindingID, h.NodeID = pgconv.UUID(r.BindingID), pgconv.UUID(r.NodeID)
		h.Weight, h.Remark, h.ChainGate = int(r.Weight), r.Remark, r.ChainGateID
		h.RegionCode = r.RegionCode
		if r.Unreachable {
			h.UnreachableSince = pgconv.Time(r.LastStatusChange)
		}
		if r.Protocol == "xray" && (r.Subprotocol == "vless" || r.Subprotocol == "trojan") {
			var opts render.RealityLink
			// Legacy JSON columns may contain a non-string in a link field.
			// Do not turn an arbitrary object into URI text or stall revocations
			// for every subscriber because one host cannot be rendered.
			if err := json.Unmarshal(r.Options, &opts); err == nil {
				h.Kind = r.Subprotocol
				if r.EntryCascadeID != "" {
					// Older mirrors refuse this kind rather than emitting an untagged entry.
					h.Kind = "cascade-" + h.Kind
					h.CascadeID = r.EntryCascadeID
				}
				h.Link = opts
			}
		} else if r.Protocol == "hysteria" {
			h.Hysteria = hysteriaOptions(r.HysteriaOptions, r.NodeAddress)
		} else if r.Protocol == "shadowsocks" {
			var opts render.ShadowsocksOptions
			if json.Unmarshal(r.ShadowsocksOptions, &opts) == nil && opts.Valid() {
				h.Shadowsocks = &opts
			}
		} else {
			projectClientOptions(&h, r)
		}
		if h.Kind != "unsupported" || h.Hysteria != nil || h.Shadowsocks != nil || h.Extra != nil {
			if h.Link.Host == "" {
				h.Link.Host = addressHost(r.NodeAddress)
				if r.AdvertisedHost.Valid {
					h.Link.Host = r.AdvertisedHost.String
				}
			}
			h.Link.Port = int(r.Port)
			h.Link.Name = serverName(r.Remark, r.NodeName, r.Country)
		}
		h.Full = fullHostOptions(r, h)
		out = append(out, h)
	}
	return out, nil
}

// OperatorCatalog builds only the catalog needed by the user's card. Its
// queries share the transaction that read the account and memberships. An
// operator endpoint list does not use client templates or response rules.
func OperatorCatalog(ctx context.Context, db sqlcgen.DBTX, id uuid.UUID, user contract.UserRecord, groups []contract.SquadRecord, filter func([]DirectHost) ([]DirectHost, error)) (Snapshot, error) {
	policy, err := productaccess.Load(ctx, db)
	if err != nil {
		return Snapshot{}, fmt.Errorf("read operator product access: %w", err)
	}
	s := Snapshot{Users: []contract.UserRecord{user}, Squads: groups, ProductAccess: policy}
	s.DirectSettings, err = readDirectBaseSettings(ctx, db)
	if err != nil {
		return Snapshot{}, err
	}
	s.DirectSettings.Full = &FullSettings{JSONCatalog: true}
	target := pgtype.UUID{Bytes: id, Valid: true}
	s.DirectHosts, err = readDirectHosts(ctx, db, target)
	if err != nil {
		return Snapshot{}, err
	}
	// Resolve peers and route variants only for publishable entries.
	if filter == nil {
		return Snapshot{}, fmt.Errorf("missing operator host filter")
	}
	s.DirectHosts, err = filter(s.DirectHosts)
	if err != nil {
		return Snapshot{}, err
	}
	s.AWGPeers, err = readAWGPeers(ctx, db, s.DirectHosts, target)
	if err != nil {
		return Snapshot{}, err
	}
	s.CascadeRecords, err = ReadCascadeRecords(ctx, db, s.DirectHosts)
	if err != nil {
		return Snapshot{}, err
	}
	return s, nil
}

// Link lists require only existence. A prepared address is scoped to the user and an authorized profile.
type AWGPeer struct {
	UserID    string `json:"userId"`
	ProfileID string `json:"profileId"`
	IP        string `json:"ip,omitempty"`
}

func ReadAWGPeers(ctx context.Context, db sqlcgen.DBTX, hosts []DirectHost) ([]AWGPeer, error) {
	return readAWGPeers(ctx, db, hosts, pgtype.UUID{})
}

func readAWGPeers(ctx context.Context, db sqlcgen.DBTX, hosts []DirectHost, userID pgtype.UUID) ([]AWGPeer, error) {
	seen := map[string]bool{}
	var profiles, hostIDs, gateIDs []pgtype.UUID
	for _, host := range hosts {
		if host.Extra == nil || host.Extra.Kind != "amneziawg" {
			continue
		}
		if host.ID != "" {
			var hostID pgtype.UUID
			if err := hostID.Scan(host.ID); err != nil {
				return nil, fmt.Errorf("invalid AWG host ID: %w", err)
			}
			var gateID pgtype.UUID // SQL NULL denotes a direct host.
			if host.ChainGate != "" {
				if err := gateID.Scan(host.ChainGate); err != nil {
					return nil, fmt.Errorf("invalid AWG chain gate: %w", err)
				}
			}
			hostIDs = append(hostIDs, hostID)
			gateIDs = append(gateIDs, gateID)
		}
		if seen[host.ProfileID] {
			continue
		}
		var id pgtype.UUID
		if err := id.Scan(host.ProfileID); err != nil {
			return nil, fmt.Errorf("invalid AWG profile ID: %w", err)
		}
		profiles = append(profiles, id)
		seen[host.ProfileID] = true
	}
	if len(profiles) == 0 {
		return nil, nil
	}
	rows, err := sqlcgen.New(db).SubscriptionAWGPeers(ctx, sqlcgen.SubscriptionAWGPeersParams{ProfileIds: profiles, HostIds: hostIDs, GateIds: gateIDs, SubscriberID: userID})
	if err != nil {
		return nil, fmt.Errorf("query subscription AWG peers: %w", err)
	}
	result := make([]AWGPeer, 0, len(rows))
	for _, row := range rows {
		peer := AWGPeer{UserID: pgconv.UUID(row.UserID), ProfileID: pgconv.UUID(row.ProfileID)}
		if ip, err := netip.ParseAddr(row.Ip); err == nil && ip.Is4() {
			peer.IP = ip.String()
		}
		result = append(result, peer)
	}
	return result, nil
}
