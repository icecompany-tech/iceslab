// Package contract is what the Subscribers context (level 6, 03-domain.md, section 3)
// shows the contexts above it: read models and nothing that writes. It only grows
// (codex, rule 21): a field can be added, never taken away or renamed.
package contract

import "time"

// UserRecord is a user as the subscription needs it: who may get a subscription and
// with which secrets. No token in clear: the subscription finds a user by the token's
// sha256, so a copy of the record does not hand out working links.
type UserRecord struct {
	ID       string
	ShortID  string
	Username string
	// TokenSHA256 is the hex sha256 of the subscription token.
	TokenSHA256 string
	// Status as stored: active, disabled, expired, limited.
	Status    string
	ExpireAt  *time.Time
	RevokedAt *time.Time
	// TrafficLimitBytes nil or 0 is no limit.
	TrafficLimitBytes    *int64
	TrafficUsedBytes     *int64 // nil on snapshots predating the public JSON contract.
	TrafficLimitStrategy string
	// HwidDeviceLimit nil takes the squads' limit, 0 is no limit (A-148).
	HwidDeviceLimit       *int32
	HWID                  *HWIDSnapshot
	RoutingPreset         *string
	CustomRoutingPresetID *string
	EnabledProtocols      []string
	SquadIDs              []string
	Credentials           Credentials
}

// Credentials are the user's secrets for the protocols. tuic, anytls, shadowtls and
// shadowsocks derive theirs from XrayUUID (03-domain.md, section 2).
type Credentials struct {
	XrayUUID            string
	HysteriaPassword    string
	NaivePassword       string
	AmneziawgPrivateKey string
	AmneziawgPublicKey  string
}

// SquadHostGrant records the complete profile and host lists for one squad.
// A nil list is unknown. An explicit empty HostIDs grants every host of its profiles.
type SquadHostGrant struct {
	ProfileIDs []string `json:"profileIds"`
	HostIDs    []string `json:"hostIds"`
}

// SquadRecord is a squad's settings and host grants in the subscription snapshot.
type SquadRecord struct {
	HostGrant             *SquadHostGrant
	ID                    string
	Name                  string
	HwidDeviceLimit       *int32
	RoutingPreset         *string
	CustomRoutingPresetID *string
}
