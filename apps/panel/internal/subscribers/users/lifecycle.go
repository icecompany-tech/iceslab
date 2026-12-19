package users

import (
	"crypto/ecdh"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/google/uuid"
)

var (
	errUsernameTaken      = errors.New("subscriber username taken")
	errImportedTokenTaken = errors.New("subscriber token taken")
	errSourceIDTaken      = errors.New("subscriber source ID taken")
	errSourceErased       = errors.New("subscriber source erased")
	errShortIDTaken       = errors.New("subscriber short ID taken")
	errUnknownUnique      = errors.New("subscriber unique conflict")
	errLifecycleWrite     = errors.New("subscriber change failed")
)

// addDays matches JavaScript Date's day span within its representable range.
func addDays(at time.Time, days int64) (time.Time, error) {
	const millisPerDay int64 = 86400000
	const maxDate int64 = 8640000000000000
	ms := at.UnixMilli()
	if days < 1 || days > (maxDate-ms)/millisPerDay {
		return time.Time{}, ErrUserUpdateOutOfRange
	}
	return time.UnixMilli(ms + days*millisPerDay).UTC(), nil
}

func auditUserName(s string) string {
	if s == "" {
		return "[redacted]"
	}
	runes := []rune(strings.TrimSpace(s))
	if len(runes) <= 2 {
		return "***"
	}
	return string(runes[:2]) + "***"
}

type UserAudit struct {
	Action      string
	TargetID    *uuid.UUID
	TargetLabel string
	Detail      json.RawMessage
}

type CreateUserInput struct {
	UpdateUserInput
	Username                string
	ImportedToken, SourceID *string
	VLESSID                 *uuid.UUID
	CreatedAt               *time.Time
	ExpireDays              *int64
}

type BulkInput struct {
	UserIDs    []uuid.UUID
	Action     string
	ExpireDays *int64
}
type BulkFailure struct {
	UserID uuid.UUID `json:"userId"`
	Error  string    `json:"error"`
}
type BulkResult struct {
	Action    string        `json:"action"`
	Requested int           `json:"requested"`
	Succeeded int           `json:"succeeded"`
	OK        []uuid.UUID   `json:"ok"`
	Failed    []BulkFailure `json:"failed"`
}

type credentialSet struct {
	short, token, hysteria, naive, wgPrivate, wgPublic string
	xray                                               uuid.UUID
}

func freshCredentials() (credentialSet, error) {
	var entropy [88]byte
	_, _ = rand.Read(entropy[:])
	key, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		return credentialSet{}, errors.New("could not create subscriber credentials")
	}
	// Store the clamped private value carried by wg genkey and OpenSSL X25519.
	secret := key.Bytes()
	secret[0] &= 248
	secret[31] = (secret[31] & 127) | 64
	return credentialSet{
		short: hex.EncodeToString(entropy[:8]), token: base64.RawURLEncoding.EncodeToString(entropy[8:40]),
		hysteria: base64.RawURLEncoding.EncodeToString(entropy[40:64]), naive: base64.RawURLEncoding.EncodeToString(entropy[64:88]),
		wgPrivate: base64.StdEncoding.EncodeToString(secret), wgPublic: base64.StdEncoding.EncodeToString(key.PublicKey().Bytes()), xray: uuid.New(),
	}, nil
}
