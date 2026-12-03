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
)

// FormatVersion is the snapshot's format. It goes up when a reader of the old
// format would misread the new one; a field added to a record does not raise it.
const FormatVersion = 1

// Snapshot is one build.
type Snapshot struct {
	Format  int
	BuiltAt time.Time
	Users   []contract.UserRecord
	Squads  []contract.SquadRecord
}

// ErrUnknownFormat is a snapshot this reader cannot read: a newer `api`.
var ErrUnknownFormat = errors.New("snapshot: unknown format")

// ErrBroken is a stream that ended early or does not add up.
var ErrBroken = errors.New("snapshot: broken stream")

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
	Kind                  string  `json:"kind"`
	ID                    string  `json:"id"`
	Name                  string  `json:"name"`
	HwidDeviceLimit       *int32  `json:"hwidDeviceLimit,omitempty"`
	RoutingPreset         *string `json:"routingPreset,omitempty"`
	CustomRoutingPresetID *string `json:"customRoutingPresetId,omitempty"`
}

type userLine struct {
	Kind                  string   `json:"kind"`
	ID                    string   `json:"id"`
	ShortID               string   `json:"shortId"`
	Username              string   `json:"username"`
	TokenSHA256           string   `json:"tokenSha256"`
	Status                string   `json:"status"`
	ExpireAt              string   `json:"expireAt,omitempty"`
	RevokedAt             string   `json:"revokedAt,omitempty"`
	TrafficLimitBytes     *int64   `json:"trafficLimitBytes,omitempty"`
	TrafficLimitStrategy  string   `json:"trafficLimitStrategy"`
	HwidDeviceLimit       *int32   `json:"hwidDeviceLimit,omitempty"`
	RoutingPreset         *string  `json:"routingPreset,omitempty"`
	CustomRoutingPresetID *string  `json:"customRoutingPresetId,omitempty"`
	EnabledProtocols      []string `json:"enabledProtocols"`
	SquadIDs              []string `json:"squadIds"`
	XrayUUID              string   `json:"xrayUuid"`
	HysteriaPassword      string   `json:"hysteriaPassword"`
	NaivePassword         string   `json:"naivePassword"`
	AmneziawgPrivateKey   string   `json:"amneziawgPrivateKey"`
	AmneziawgPublicKey    string   `json:"amneziawgPublicKey"`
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
	for _, q := range s.Squads {
		if err := enc.Encode(squadLine{
			Kind: "squad", ID: q.ID, Name: q.Name, HwidDeviceLimit: q.HwidDeviceLimit,
			RoutingPreset: q.RoutingPreset, CustomRoutingPresetID: q.CustomRoutingPresetID,
		}); err != nil {
			return nil, fmt.Errorf("squad %s: %w", q.ID, err)
		}
	}
	for _, u := range s.Users {
		if err := enc.Encode(userLine{
			Kind: "user", ID: u.ID, ShortID: u.ShortID, Username: u.Username, TokenSHA256: u.TokenSHA256,
			Status: u.Status, ExpireAt: formatTime(u.ExpireAt), RevokedAt: formatTime(u.RevokedAt),
			TrafficLimitBytes: u.TrafficLimitBytes, TrafficLimitStrategy: u.TrafficLimitStrategy,
			HwidDeviceLimit: u.HwidDeviceLimit, RoutingPreset: u.RoutingPreset,
			CustomRoutingPresetID: u.CustomRoutingPresetID, EnabledProtocols: nonNil(u.EnabledProtocols),
			SquadIDs: nonNil(u.SquadIDs), XrayUUID: u.Credentials.XrayUUID,
			HysteriaPassword: u.Credentials.HysteriaPassword, NaivePassword: u.Credentials.NaivePassword,
			AmneziawgPrivateKey: u.Credentials.AmneziawgPrivateKey, AmneziawgPublicKey: u.Credentials.AmneziawgPublicKey,
		}); err != nil {
			return nil, fmt.Errorf("user %s: %w", u.ID, err)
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
	if err := enc.Encode(header{Kind: "header", Format: s.Format, BuiltAt: formatTime(&s.BuiltAt)}); err != nil {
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
func Decode(r io.Reader) (Snapshot, error) {
	zr, err := gzip.NewReader(r)
	if err != nil {
		return Snapshot{}, fmt.Errorf("%w: %w", ErrBroken, err)
	}
	defer func() { _ = zr.Close() }()
	return DecodeLines(zr)
}

// DecodeLines reads NDJSON that is not compressed.
func DecodeLines(r io.Reader) (Snapshot, error) {
	scan := bufio.NewScanner(r)
	scan.Buffer(make([]byte, 64<<10), maxLine)
	if !scan.Scan() {
		return Snapshot{}, fmt.Errorf("%w: no header", ErrBroken)
	}
	var h header
	if err := json.Unmarshal(scan.Bytes(), &h); err != nil || h.Kind != "header" {
		return Snapshot{}, fmt.Errorf("%w: first line is not a header", ErrBroken)
	}
	if h.Format != FormatVersion {
		return Snapshot{}, fmt.Errorf("%w: %d, this build reads %d", ErrUnknownFormat, h.Format, FormatVersion)
	}
	built, err := parseTime(h.BuiltAt)
	if err != nil || built == nil {
		return Snapshot{}, fmt.Errorf("%w: header time", ErrBroken)
	}
	out := Snapshot{Format: h.Format, BuiltAt: *built}
	hash := sha256.New()
	for scan.Scan() {
		line := scan.Bytes()
		var kind struct {
			Kind string `json:"kind"`
		}
		if err := json.Unmarshal(line, &kind); err != nil {
			return Snapshot{}, fmt.Errorf("%w: %w", ErrBroken, err)
		}
		switch kind.Kind {
		case "end":
			var e end
			if err := json.Unmarshal(line, &e); err != nil {
				return Snapshot{}, fmt.Errorf("%w: %w", ErrBroken, err)
			}
			if e.Users != len(out.Users) || e.Squads != len(out.Squads) || e.Content != hex.EncodeToString(hash.Sum(nil)) {
				return Snapshot{}, fmt.Errorf("%w: the end line does not match the records", ErrBroken)
			}
			return out, nil
		case "squad":
			var q squadLine
			if err := json.Unmarshal(line, &q); err != nil {
				return Snapshot{}, fmt.Errorf("%w: %w", ErrBroken, err)
			}
			out.Squads = append(out.Squads, contract.SquadRecord{
				ID: q.ID, Name: q.Name, HwidDeviceLimit: q.HwidDeviceLimit,
				RoutingPreset: q.RoutingPreset, CustomRoutingPresetID: q.CustomRoutingPresetID,
			})
		case "user":
			u, err := userOf(line)
			if err != nil {
				return Snapshot{}, err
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

func userOf(line []byte) (contract.UserRecord, error) {
	var u userLine
	if err := json.Unmarshal(line, &u); err != nil {
		return contract.UserRecord{}, fmt.Errorf("%w: %w", ErrBroken, err)
	}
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
		TrafficLimitBytes: u.TrafficLimitBytes, TrafficLimitStrategy: u.TrafficLimitStrategy,
		HwidDeviceLimit: u.HwidDeviceLimit, RoutingPreset: u.RoutingPreset,
		CustomRoutingPresetID: u.CustomRoutingPresetID, EnabledProtocols: nonNil(u.EnabledProtocols),
		SquadIDs: nonNil(u.SquadIDs),
		Credentials: contract.Credentials{
			XrayUUID: u.XrayUUID, HysteriaPassword: u.HysteriaPassword, NaivePassword: u.NaivePassword,
			AmneziawgPrivateKey: u.AmneziawgPrivateKey, AmneziawgPublicKey: u.AmneziawgPublicKey,
		},
	}, nil
}
