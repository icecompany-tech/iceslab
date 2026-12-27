// Package snapshot is the subscription's input data as the role `api` builds it and
// the role `sub` takes it (bets/c1-subscription.md, slice 1; 01-target.md,
// «Подписка», В1, В8). Input, not finished answers: `sub` renders from it.
//
// On the wire it is NDJSON in gzip: a header line, record lines, an end line. The
// header carries the format's version: a `sub` that does not know it keeps the
// snapshot it has and raises an alarm (Bk-173). The end line carries the count and
// the sha256 of the record lines, so a stream cut short is never applied.
package snapshot

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/contract"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/contract/productaccess"
)

// FormatVersion is the snapshot's format. It goes up when a reader of the old
// format would misread the new one; a field added to a record does not raise it.
const FormatVersion = 1

// ProductAccessFormat requires a complete, enforced product catalog.
const ProductAccessFormat = 2

// SupportedFormat reports the two formats understood by this reader.
func SupportedFormat(version int) bool {
	return version == FormatVersion || version == ProductAccessFormat
}

// Snapshot is one build.
type Snapshot struct {
	DeviceOnlyAWG  map[string][]string // Per-user profiles issued outside the legacy subscription.
	Format         int
	BuiltAt        time.Time
	Users          []contract.UserRecord
	Squads         []contract.SquadRecord
	CascadeRecords []CascadeRecord // nil for producers without cascade projection.
	AWGPeers       []AWGPeer       // Prepared allocations; older producers supply only existence.
	DirectSettings *DirectSettings // nil for producers predating multi-host selection.
	ProductAccess  *productaccess.Policy
	DirectHosts    []DirectHost // nil denotes a producer without direct host records.
}

// ErrUnknownFormat is a snapshot this reader cannot read: a newer `api`.
var ErrUnknownFormat = errors.New("snapshot: unknown format")

// ErrBroken is a stream that ended early or does not add up.
var ErrBroken = errors.New("snapshot: broken stream")

type hostCatalogLine struct {
	Kind     string          `json:"kind"`
	Count    int             `json:"count"`
	Settings *DirectSettings `json:"settings,omitempty"`
}
type awgPeerLine struct {
	Kind string `json:"kind"`
	AWGPeer
}

type cascadeLine struct {
	Kind   string        `json:"kind"`
	Record CascadeRecord `json:"record"`
}
type cascadeHeader struct {
	Kind  string `json:"kind"`
	Count int    `json:"count"`
}
type directHostLine struct {
	Kind string     `json:"kind"`
	Host DirectHost `json:"host"`
}

type header struct {
	Kind    string `json:"kind"`
	Format  int    `json:"format"`
	BuiltAt string `json:"builtAt"`
}

type end struct {
	Kind    string `json:"kind"`
	Users   int    `json:"users"`
	Squads  int    `json:"squads"`
	Content string `json:"sha256"`
}

type squadLine struct {
	HostGrant             *contract.SquadHostGrant `json:"hostGrant,omitempty"`
	GrantParts            int                      `json:"grantParts,omitempty"`
	Kind                  string                   `json:"kind"`
	ID                    string                   `json:"id"`
	Name                  string                   `json:"name"`
	HwidDeviceLimit       *int32                   `json:"hwidDeviceLimit,omitempty"`
	RoutingPreset         *string                  `json:"routingPreset,omitempty"`
	CustomRoutingPresetID *string                  `json:"customRoutingPresetId,omitempty"`
}

// Split large grants so even a squad with tens of thousands of hosts fits
// the reader's per-line bound. The first line always distinguishes an empty
// host list from a restriction, even if a reader only understands that line.
const grantChunkSize = 1024

type grantPart struct {
	Kind       string   `json:"kind"`
	SquadID    string   `json:"squadId"`
	Part       int      `json:"part"`
	ProfileIDs []string `json:"profileIds"`
	HostIDs    []string `json:"hostIds"`
}

func takeGrant(g contract.SquadHostGrant) (first, rest contract.SquadHostGrant) {
	p, h := min(len(g.ProfileIDs), grantChunkSize), min(len(g.HostIDs), grantChunkSize)
	return contract.SquadHostGrant{ProfileIDs: g.ProfileIDs[:p], HostIDs: g.HostIDs[:h]},
		contract.SquadHostGrant{ProfileIDs: g.ProfileIDs[p:], HostIDs: g.HostIDs[h:]}
}

type userLine struct {
	DeviceOnlyAWG         []string      `json:"deviceOnlyAwg,omitempty"`
	Devices               *deviceHeader `json:"devices,omitempty"`
	Kind                  string        `json:"kind"`
	ID                    string        `json:"id"`
	ShortID               string        `json:"shortId"`
	Username              string        `json:"username"`
	TokenSHA256           string        `json:"tokenSha256"`
	Status                string        `json:"status"`
	ExpireAt              string        `json:"expireAt,omitempty"`
	RevokedAt             string        `json:"revokedAt,omitempty"`
	TrafficLimitBytes     *int64        `json:"trafficLimitBytes,omitempty"`
	TrafficUsedBytes      *int64        `json:"trafficUsedBytes,omitempty"`
	TrafficLimitStrategy  string        `json:"trafficLimitStrategy"`
	HwidDeviceLimit       *int32        `json:"hwidDeviceLimit,omitempty"`
	RoutingPreset         *string       `json:"routingPreset,omitempty"`
	CustomRoutingPresetID *string       `json:"customRoutingPresetId,omitempty"`
	EnabledProtocols      []string      `json:"enabledProtocols"`
	SquadIDs              []string      `json:"squadIds"`
	XrayUUID              string        `json:"xrayUuid"`
	HysteriaPassword      string        `json:"hysteriaPassword"`
	NaivePassword         string        `json:"naivePassword"`
	AmneziawgPrivateKey   string        `json:"amneziawgPrivateKey"`
	AmneziawgPublicKey    string        `json:"amneziawgPublicKey"`
}

// timeLayout is the old backend's toISOString: UTC, milliseconds, Z.
const timeLayout = "2006-01-02T15:04:05.000Z"

func formatTime(t *time.Time) string {
	if t == nil {
		return ""
	}
	return t.UTC().Format(timeLayout)
}

func parseTime(s string) (*time.Time, error) {
	if s == "" {
		return nil, nil
	}
	t, err := time.Parse(timeLayout, s)
	if err != nil {
		return nil, fmt.Errorf("time %q: %w", s, err)
	}
	return &t, nil
}

func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

// content writes the record lines, the part the fingerprint and the end line cover.
func content(s Snapshot) ([]byte, error) {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if err := writeProductAccess(enc, s.ProductAccess); err != nil {
		return nil, err
	}
	if s.DirectHosts != nil {
		if err := enc.Encode(hostCatalogLine{Kind: "directHostCatalog", Count: len(s.DirectHosts), Settings: s.DirectSettings}); err != nil {
			return nil, fmt.Errorf("encode direct host catalog: %w", err)
		}
		if s.DirectSettings != nil && s.DirectSettings.Full != nil {
			if err := encodeConfigRecords(enc, s.DirectSettings.Full); err != nil {
				return nil, err
			}
			if !s.validExtendedGates() {
				return nil, fmt.Errorf("%w: missing host format gates", ErrBroken)
			}
			if err := writeRequestPolicy(enc, s.DirectSettings.Full); err != nil {
				return nil, err
			}
		}
		for _, host := range s.DirectHosts {
			if err := enc.Encode(directHostLine{"directHost", host}); err != nil {
				return nil, fmt.Errorf("encode direct host: %w", err)
			}
		}
	}
	for _, peer := range s.AWGPeers {
		if err := enc.Encode(awgPeerLine{"awgPeer", peer}); err != nil {
			return nil, fmt.Errorf("encode awg peer: %w", err)
		}
	}
	if s.CascadeRecords != nil {
		if err := enc.Encode(cascadeHeader{"cascadeCatalog", len(s.CascadeRecords)}); err != nil {
			return nil, fmt.Errorf("encode cascade catalog: %w", err)
		}
		for _, row := range s.CascadeRecords {
			if err := enc.Encode(cascadeLine{"cascadeRelation", row}); err != nil {
				return nil, fmt.Errorf("encode cascade relation: %w", err)
			}
		}
	}
	for _, q := range s.Squads {
		line := squadLine{
			Kind: "squad", ID: q.ID, Name: q.Name, HwidDeviceLimit: q.HwidDeviceLimit,
			RoutingPreset: q.RoutingPreset, CustomRoutingPresetID: q.CustomRoutingPresetID,
		}
		var remaining contract.SquadHostGrant
		if q.HostGrant != nil {
			var head contract.SquadHostGrant
			head, remaining = takeGrant(*q.HostGrant)
			line.HostGrant = &head
			n := max(len(remaining.ProfileIDs), len(remaining.HostIDs))
			line.GrantParts = (n + grantChunkSize - 1) / grantChunkSize
		}
		if err := enc.Encode(line); err != nil {
			return nil, fmt.Errorf("squad %s: %w", q.ID, err)
		}
		for part := 1; part <= line.GrantParts; part++ {
			var chunk contract.SquadHostGrant
			chunk, remaining = takeGrant(remaining)
			if err := enc.Encode(grantPart{Kind: "squadGrantPart", SquadID: q.ID, Part: part, ProfileIDs: chunk.ProfileIDs, HostIDs: chunk.HostIDs}); err != nil {
				return nil, fmt.Errorf("squad %s grant part %d: %w", q.ID, part, err)
			}
		}
	}
	for _, u := range s.Users {
		if err := enc.Encode(userLine{
			DeviceOnlyAWG: s.DeviceOnlyAWG[u.ID], Devices: deviceHeaderFor(u.HWID), Kind: "user", ID: u.ID, ShortID: u.ShortID, Username: u.Username, TokenSHA256: u.TokenSHA256,
			Status: u.Status, ExpireAt: formatTime(u.ExpireAt), RevokedAt: formatTime(u.RevokedAt),
			TrafficUsedBytes: u.TrafficUsedBytes, TrafficLimitBytes: u.TrafficLimitBytes, TrafficLimitStrategy: u.TrafficLimitStrategy,
			HwidDeviceLimit: u.HwidDeviceLimit, RoutingPreset: u.RoutingPreset,
			CustomRoutingPresetID: u.CustomRoutingPresetID, EnabledProtocols: nonNil(u.EnabledProtocols),
			SquadIDs: nonNil(u.SquadIDs), XrayUUID: u.Credentials.XrayUUID,
			HysteriaPassword: u.Credentials.HysteriaPassword, NaivePassword: u.Credentials.NaivePassword,
			AmneziawgPrivateKey: u.Credentials.AmneziawgPrivateKey, AmneziawgPublicKey: u.Credentials.AmneziawgPublicKey,
		}); err != nil {
			return nil, fmt.Errorf("user %s: %w", u.ID, err)
		}
		if err := writeDevices(enc, u); err != nil {
			return nil, err
		}
	}
	return b.Bytes(), nil
}

// Fingerprint is the sha256 of the records, the same whenever the data is: the
// build time is not in it.
func Fingerprint(s Snapshot) (string, error) {
	c, err := content(s)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(c)
	return hex.EncodeToString(sum[:]), nil
}

// Lines writes the snapshot as NDJSON, not compressed: what Encode gzips, and what
// the golden file holds.
func Lines(s Snapshot) ([]byte, error) {
	c, err := content(s)
	if err != nil {
		return nil, err
	}
	sum := sha256.Sum256(c)
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(header{Kind: "header", Format: s.WireFormat(), BuiltAt: formatTime(&s.BuiltAt)}); err != nil {
		return nil, fmt.Errorf("header: %w", err)
	}
	b.Write(c)
	if err := enc.Encode(end{Kind: "end", Users: len(s.Users), Squads: len(s.Squads), Content: hex.EncodeToString(sum[:])}); err != nil {
		return nil, fmt.Errorf("end: %w", err)
	}
	return b.Bytes(), nil
}

// Encode is Lines in gzip.
func Encode(s Snapshot) ([]byte, error) {
	lines, err := Lines(s)
	if err != nil {
		return nil, err
	}
	var b bytes.Buffer
	zw := gzip.NewWriter(&b)
	if _, err := zw.Write(lines); err != nil {
		return nil, fmt.Errorf("gzip: %w", err)
	}
	if err := zw.Close(); err != nil {
		return nil, fmt.Errorf("gzip: %w", err)
	}
	return b.Bytes(), nil
}

// maxLine bounds one record line: a user with every field is well under a kilobyte.
const maxLine = 1 << 20

// Decode reads a gzip stream. A format it does not know is ErrUnknownFormat before
// any record is read; a stream that ends early or does not match its end line is
// ErrBroken. Either way nothing of it is returned.
func Decode(r io.Reader) (Snapshot, error) { return decodeStream(r, "") }

// DecodeTagged also checks that the HTTP entity tag names these exact wire records.
func DecodeTagged(r io.Reader, fingerprint string) (Snapshot, error) {
	if len(fingerprint) != 2*sha256.Size {
		return Snapshot{}, fmt.Errorf("%w: invalid entity tag", ErrBroken)
	}
	return decodeStream(r, fingerprint)
}

func decodeStream(r io.Reader, expected string) (Snapshot, error) {
	zr, err := gzip.NewReader(r)
	if err != nil {
		return Snapshot{}, fmt.Errorf("%w: %w", ErrBroken, err)
	}
	defer func() { _ = zr.Close() }()
	return decodeLines(zr, expected)
}

// DecodeLines reads NDJSON that is not compressed.
func DecodeLines(r io.Reader) (Snapshot, error) { return decodeLines(r, "") }

func decodeLines(r io.Reader, expected string) (Snapshot, error) {
	scan := bufio.NewScanner(r)
	scan.Buffer(make([]byte, 64<<10), maxLine)
	if !scan.Scan() {
		return Snapshot{}, fmt.Errorf("%w: no header", ErrBroken)
	}
	var h header
	if err := json.Unmarshal(scan.Bytes(), &h); err != nil || h.Kind != "header" {
		return Snapshot{}, fmt.Errorf("%w: first line is not a header", ErrBroken)
	}
	if !SupportedFormat(h.Format) {
		return Snapshot{}, fmt.Errorf("%w: %d", ErrUnknownFormat, h.Format)
	}
	built, err := parseTime(h.BuiltAt)
	if err != nil || built == nil {
		return Snapshot{}, fmt.Errorf("%w: header time", ErrBroken)
	}
	out := Snapshot{Format: h.Format, BuiltAt: *built}
	hostCount, cascadeCount := -1, -1
	var config configRecordReader
	var policy requestPolicyReader
	var products productAccessReader
	hash := sha256.New()
	var needParts, receivedParts, deviceRemaining int
	for scan.Scan() {
		line := scan.Bytes()
		var kind struct {
			Kind string `json:"kind"`
		}
		if err := json.Unmarshal(line, &kind); err != nil {
			return Snapshot{}, fmt.Errorf("%w: %w", ErrBroken, err)
		}
		if needParts != receivedParts && kind.Kind != "squadGrantPart" {
			return Snapshot{}, fmt.Errorf("%w: missing squad grant part", ErrBroken)
		}
		if config.parts != 0 && kind.Kind != "fullConfigPart" {
			return Snapshot{}, fmt.Errorf("%w: interrupted configuration record", ErrBroken)
		}
		if next := policy.nextKind(); next != "" && kind.Kind != next {
			return Snapshot{}, fmt.Errorf("%w: incomplete request policy", ErrBroken)
		}
		if deviceRemaining > 0 && kind.Kind != "userDevicePart" {
			return Snapshot{}, fmt.Errorf("%w: missing device part", ErrBroken)
		}
		switch kind.Kind {
		case "userDevicePart":
			deviceRemaining, err = readDevices(line, out.Users, deviceRemaining)
			if err != nil {
				return Snapshot{}, err
			}
		case "requestPolicy", "requestRule", "requestTemplate", "requestTemplateName", "requestTemplateExtra", "requestRoutingPart":
			if out.DirectSettings == nil {
				return Snapshot{}, fmt.Errorf("%w: missing policy settings", ErrBroken)
			}
			if err := policy.read(kind.Kind, line, out.DirectSettings.Full); err != nil {
				return Snapshot{}, err
			}
		case "productAccess", "productBinding", "productAssignment":
			if out.Format != ProductAccessFormat {
				return Snapshot{}, fmt.Errorf("%w: product records require format %d", ErrBroken, ProductAccessFormat)
			}
			if err := products.read(kind.Kind, line); err != nil {
				return Snapshot{}, err
			}
		case "awgPeer":
			var rec awgPeerLine
			if err := json.Unmarshal(line, &rec); err != nil || rec.UserID == "" || rec.ProfileID == "" {
				return Snapshot{}, fmt.Errorf("%w: invalid AWG peer relation", ErrBroken)
			}
			out.AWGPeers = append(out.AWGPeers, rec.AWGPeer)
		case "cascadeCatalog":
			var header cascadeHeader
			if err := json.Unmarshal(line, &header); err != nil || header.Count < 0 || cascadeCount != -1 {
				return Snapshot{}, fmt.Errorf("%w: invalid cascade catalog", ErrBroken)
			}
			cascadeCount = header.Count
			out.CascadeRecords = []CascadeRecord{}
		case "cascadeRelation":
			var row cascadeLine
			if err := json.Unmarshal(line, &row); err != nil || len(out.CascadeRecords) >= cascadeCount || !row.Record.valid() {
				return Snapshot{}, fmt.Errorf("%w: invalid cascade relation", ErrBroken)
			}
			out.CascadeRecords = append(out.CascadeRecords, row.Record)
		case "directHostCatalog":
			var cat hostCatalogLine
			if err := json.Unmarshal(line, &cat); err != nil || cat.Count < 0 || hostCount != -1 {
				return Snapshot{}, fmt.Errorf("%w: invalid direct host catalog", ErrBroken)
			}
			if cat.Settings != nil && cat.Settings.EntryPoolSize < 0 {
				return Snapshot{}, fmt.Errorf("%w: negative entry pool size", ErrBroken)
			}
			out.DirectSettings = cat.Settings
			hostCount = cat.Count
			out.DirectHosts = []DirectHost{}
		case "presetListFailure":
			if out.DirectSettings == nil || out.DirectSettings.Full == nil {
				return Snapshot{}, fmt.Errorf("%w: missing full configuration header", ErrBroken)
			}
			if err := readPresetListFailure(line, out.DirectSettings.Full); err != nil {
				return Snapshot{}, err
			}
		case "fullConfigPart":
			if out.DirectSettings == nil || out.DirectSettings.Full == nil {
				return Snapshot{}, fmt.Errorf("%w: missing full configuration header", ErrBroken)
			}
			if err := config.read(line, out.DirectSettings.Full); err != nil {
				return Snapshot{}, err
			}
		case "directHost":
			var record directHostLine
			if err := json.Unmarshal(line, &record); err != nil || len(out.DirectHosts) >= hostCount || record.Host.ID == "" || record.Host.ProfileID == "" {
				return Snapshot{}, fmt.Errorf("%w: invalid direct host", ErrBroken)
			}
			if out.DirectSettings != nil && (record.Host.BindingID == "" || record.Host.NodeID == "") {
				return Snapshot{}, fmt.Errorf("%w: missing direct host binding or node", ErrBroken)
			}
			out.DirectHosts = append(out.DirectHosts, record.Host)
		case "end":
			if out.Format == ProductAccessFormat {
				out.ProductAccess, err = products.complete()
				if err != nil {
					return Snapshot{}, err
				}
			}
			if !out.validExtendedGates() {
				return Snapshot{}, fmt.Errorf("%w: missing host format gates", ErrBroken)
			}
			if out.DirectSettings != nil && out.DirectSettings.Full != nil && !config.domains {
				return Snapshot{}, fmt.Errorf("%w: missing domain lists", ErrBroken)
			}
			if cascadeCount >= 0 && len(out.CascadeRecords) != cascadeCount {
				return Snapshot{}, fmt.Errorf("%w: incomplete cascade catalog", ErrBroken)
			}
			if hostCount >= 0 && len(out.DirectHosts) != hostCount {
				return Snapshot{}, fmt.Errorf("%w: incomplete direct host catalog", ErrBroken)
			}
			var e end
			if err := json.Unmarshal(line, &e); err != nil {
				return Snapshot{}, fmt.Errorf("%w: %w", ErrBroken, err)
			}
			if e.Users != len(out.Users) || e.Squads != len(out.Squads) || e.Content != hex.EncodeToString(hash.Sum(nil)) || (expected != "" && e.Content != expected) {
				return Snapshot{}, fmt.Errorf("%w: the end line does not match the records", ErrBroken)
			}
			// Force the gzip reader through its checksum and trailer before applying the build.
			if scan.Scan() {
				return Snapshot{}, fmt.Errorf("%w: data after end line", ErrBroken)
			}
			if err := scan.Err(); err != nil {
				return Snapshot{}, fmt.Errorf("%w: %w", ErrBroken, err)
			}
			return out, nil
		case "squad":
			var q squadLine
			if err := json.Unmarshal(line, &q); err != nil {
				return Snapshot{}, fmt.Errorf("%w: %w", ErrBroken, err)
			}
			if q.GrantParts < 0 || (q.GrantParts > 0 && q.HostGrant == nil) {
				return Snapshot{}, fmt.Errorf("%w: invalid squad grant header", ErrBroken)
			}
			needParts, receivedParts = q.GrantParts, 0
			out.Squads = append(out.Squads, contract.SquadRecord{
				HostGrant: q.HostGrant,
				ID:        q.ID, Name: q.Name, HwidDeviceLimit: q.HwidDeviceLimit,
				RoutingPreset: q.RoutingPreset, CustomRoutingPresetID: q.CustomRoutingPresetID,
			})
		case "squadGrantPart":
			var part grantPart
			if err := json.Unmarshal(line, &part); err != nil {
				return Snapshot{}, fmt.Errorf("%w: %w", ErrBroken, err)
			}
			if receivedParts >= needParts || part.Part != receivedParts+1 || part.SquadID != out.Squads[len(out.Squads)-1].ID {
				return Snapshot{}, fmt.Errorf("%w: unexpected squad grant part", ErrBroken)
			}
			g := out.Squads[len(out.Squads)-1].HostGrant
			if (len(part.ProfileIDs) > 0 && len(g.ProfileIDs) == 0) || (len(part.HostIDs) > 0 && len(g.HostIDs) == 0) ||
				(len(part.ProfileIDs) == 0 && len(part.HostIDs) == 0) {
				return Snapshot{}, fmt.Errorf("%w: inconsistent squad grant part", ErrBroken)
			}
			g.ProfileIDs = append(g.ProfileIDs, part.ProfileIDs...)
			g.HostIDs = append(g.HostIDs, part.HostIDs...)
			receivedParts++
		case "user":
			var row userLine
			if err := json.Unmarshal(line, &row); err != nil {
				return Snapshot{}, fmt.Errorf("%w: %w", ErrBroken, err)
			}
			u, err := userOf(row)
			if err != nil {
				return Snapshot{}, err
			}
			if row.Devices != nil {
				if row.Devices.Count < 0 {
					return Snapshot{}, fmt.Errorf("%w: negative device count", ErrBroken)
				}
				deviceRemaining = row.Devices.Count
				u.HWID = &contract.HWIDSnapshot{Limit: row.Devices.Limit, DeviceHashes: []string{}}
			}
			if len(row.DeviceOnlyAWG) > 0 {
				if out.DeviceOnlyAWG == nil {
					out.DeviceOnlyAWG = make(map[string][]string)
				}
				out.DeviceOnlyAWG[u.ID] = row.DeviceOnlyAWG
			}
			out.Users = append(out.Users, u)
		default:
			// A kind added later by a newer api of the same format is skipped:
			// adding a record kind does not raise the format (rule 21).
		}
		hash.Write(line)
		hash.Write([]byte("\n"))
	}
	if err := scan.Err(); err != nil {
		return Snapshot{}, fmt.Errorf("%w: %w", ErrBroken, err)
	}
	return Snapshot{}, fmt.Errorf("%w: no end line", ErrBroken)
}

func userOf(u userLine) (contract.UserRecord, error) {
	expire, err := parseTime(u.ExpireAt)
	if err != nil {
		return contract.UserRecord{}, fmt.Errorf("%w: %w", ErrBroken, err)
	}
	revoked, err := parseTime(u.RevokedAt)
	if err != nil {
		return contract.UserRecord{}, fmt.Errorf("%w: %w", ErrBroken, err)
	}
	return contract.UserRecord{
		ID: u.ID, ShortID: u.ShortID, Username: u.Username, TokenSHA256: u.TokenSHA256,
		Status: u.Status, ExpireAt: expire, RevokedAt: revoked,
		TrafficUsedBytes: u.TrafficUsedBytes, TrafficLimitBytes: u.TrafficLimitBytes, TrafficLimitStrategy: u.TrafficLimitStrategy,
		HwidDeviceLimit: u.HwidDeviceLimit, RoutingPreset: u.RoutingPreset,
		CustomRoutingPresetID: u.CustomRoutingPresetID, EnabledProtocols: nonNil(u.EnabledProtocols),
		SquadIDs: nonNil(u.SquadIDs),
		Credentials: contract.Credentials{
			XrayUUID: u.XrayUUID, HysteriaPassword: u.HysteriaPassword, NaivePassword: u.NaivePassword,
			AmneziawgPrivateKey: u.AmneziawgPrivateKey, AmneziawgPublicKey: u.AmneziawgPublicKey,
		},
	}, nil
}

func (s *Snapshot) validExtendedGates() bool {
	if s.DirectSettings == nil || s.DirectSettings.Full == nil {
		return true
	}
	f := s.DirectSettings.Full
	extended := f.RequestPolicy != nil && f.RequestPolicy.ExtendedFrames
	for _, host := range s.DirectHosts {
		if extended && (host.Full == nil || !host.Full.ExtendedFormats) {
			return false
		}
		if f.ClientFormats && (host.Full == nil || host.Full.ClientFormatBlocks == nil || *host.Full.ClientFormatBlocks == nil) {
			return false
		}
	}
	return true
}
