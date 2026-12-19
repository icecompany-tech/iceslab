package auth

import (
	"context"
	"crypto/hmac"
	"crypto/sha1"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base32"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/netip"
	"strings"
	"time"

	"github.com/google/uuid"
	"golang.org/x/crypto/bcrypt"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
)

// LoginAudit is the login event sent to Journal without credential material.
type LoginAudit struct {
	AdminID    *uuid.UUID
	AdminLabel string
	PeerIP     netip.Addr
	TwoFactor  bool
	Locked     bool
	Refusal    string
}

// SessionConfig controls the standalone operator session routes.
type SessionConfig struct {
	TokenTTL            time.Duration
	LockoutFailures     int
	LockoutWindow       time.Duration
	LockoutDuration     time.Duration
	RecordLogin         func(context.Context, LoginAudit) error
	RecordAccountChange func(context.Context, AccountAuditDB, AccountAudit) error
	LastSuccessfulLogin func(context.Context, uuid.UUID) (*time.Time, error)
}

type Sessions struct {
	store    *DBStore
	verifier *Verifier
	cfg      SessionConfig
}

func NewSessions(store *DBStore, verifier *Verifier, cfg SessionConfig) (*Sessions, error) {
	if store == nil || store.redis == nil || verifier == nil || verifier.clock == nil || len(verifier.secret) < 32 {
		return nil, errors.New("operator sessions require PostgreSQL, Redis and the configured verifier")
	}
	if cfg.RecordLogin == nil || cfg.LastSuccessfulLogin == nil {
		return nil, errors.New("operator sessions require a sign-in journal")
	}
	if cfg.TokenTTL == 0 {
		cfg.TokenTTL = 24 * time.Hour
	}
	if cfg.LockoutFailures == 0 {
		cfg.LockoutFailures = 10
	}
	if cfg.LockoutWindow == 0 {
		cfg.LockoutWindow = 10 * time.Minute
	}
	if cfg.LockoutDuration == 0 {
		cfg.LockoutDuration = 5 * time.Minute
	}
	if cfg.TokenTTL < time.Second || cfg.LockoutFailures < 1 ||
		cfg.LockoutWindow < time.Second || cfg.LockoutDuration < time.Second {
		return nil, errors.New("invalid operator session duration or lockout limits")
	}
	return &Sessions{store: store, verifier: verifier, cfg: cfg}, nil
}

const (
	loginPerMinute        = 5
	invalidCredentials    = "INVALID_CREDENTIALS"
	totpRequired          = "TOTP_REQUIRED"
	invalidTOTP           = "INVALID_TOTP"
	accountLocked         = "ACCOUNT_LOCKED"
	operatorDummyBcrypt   = "$2b$12$C6UzMDM.H6dfI/f/IKcEeO3jKxHnL9Q8vLpJ9wq0r0aYzX1tVbW3K"
	operatorTOTPPeriodSec = 30
)

type operatorProfile struct {
	id                   uuid.UUID
	username, role       string
	createdAt, updatedAt time.Time
}

type operatorLogin struct {
	profile                  operatorProfile
	passwordHash, totpSecret string
	totpEnabled, hasLastStep bool
	lastStep                 int32
}

type loginInput struct {
	username, password, code string
}

type loginRate struct {
	remaining, reset int64
	refused          bool
}

func (s *Sessions) login(ctx context.Context, in loginInput, peer netip.Addr, peerKey string) (operatorProfile, string, *kernel.Refusal, error) {
	key := "auth:fail:" + peerKey + ":" + strings.ToLower(in.username)
	wait, err := s.store.operatorLock(ctx, key, s.cfg.LockoutFailures)
	if err != nil {
		return operatorProfile{}, "", nil, err
	}
	if wait > 0 {
		return operatorProfile{}, "", &kernel.Refusal{
			Code: accountLocked, Message: fmt.Sprintf("Account temporarily locked. Retry in ~%ds", wait),
			Fields: map[string]any{"retryAfterSeconds": wait},
		}, nil
	}
	row, found, err := s.store.operatorForLogin(ctx, in.username)
	if err != nil {
		return operatorProfile{}, "", nil, err
	}
	audit := LoginAudit{PeerIP: peer}
	hash := operatorDummyBcrypt
	if found {
		audit.AdminID, audit.AdminLabel = &row.profile.id, row.profile.username
		hash = row.passwordHash
	}
	// bcrypt uses at most the first 72 password bytes, including in Fastify.
	pw := []byte(in.password)
	validPassword := bcrypt.CompareHashAndPassword([]byte(hash), pw[:min(len(pw), 72)]) == nil
	if !found || !validPassword {
		return s.failLogin(ctx, key, audit, invalidCredentials)
	}

	at := s.verifier.clock.Now()
	var step int32
	if row.totpEnabled {
		if in.code == "" {
			return operatorProfile{}, "", &kernel.Refusal{
				Code: totpRequired, Message: "Two-factor code required",
				Fields: map[string]any{"requires2fa": true},
			}, nil
		}
		var valid bool
		step, valid = matchOperatorTOTP(row.totpSecret, in.code, at)
		if !valid || row.hasLastStep && step <= row.lastStep {
			return s.failLogin(ctx, key, audit, invalidTOTP)
		}
	}
	current, err := s.store.operatorLoginStillCurrent(ctx, row, step, at.UTC().Truncate(time.Millisecond))
	if err != nil {
		return operatorProfile{}, "", nil, err
	}
	if !current {
		if row.totpEnabled {
			return s.failLogin(ctx, key, audit, invalidTOTP)
		}
		return s.failLogin(ctx, key, audit, invalidCredentials)
	}
	if err := s.store.clearOperatorFailures(ctx, key); err != nil {
		return operatorProfile{}, "", nil, err
	}
	token, err := s.sign(row.profile, at)
	if err != nil {
		return operatorProfile{}, "", nil, err
	}
	audit.TwoFactor = row.totpEnabled
	if err := s.cfg.RecordLogin(ctx, audit); err != nil {
		return operatorProfile{}, "", nil, fmt.Errorf("record successful operator sign-in: %w", err)
	}
	return row.profile, token, nil, nil
}

func (s *Sessions) failLogin(ctx context.Context, key string, audit LoginAudit, code string) (operatorProfile, string, *kernel.Refusal, error) {
	locked, err := s.store.operatorLoginFailed(ctx, key, s.cfg)
	if err != nil {
		return operatorProfile{}, "", nil, err
	}
	audit.Refusal, audit.Locked, audit.TwoFactor = code, locked, code == invalidTOTP
	if err := s.cfg.RecordLogin(ctx, audit); err != nil {
		return operatorProfile{}, "", nil, fmt.Errorf("record refused operator sign-in: %w", err)
	}
	if audit.TwoFactor {
		return operatorProfile{}, "", &kernel.Refusal{
			Code: invalidTOTP, Message: "Invalid two-factor code", Fields: map[string]any{"requires2fa": true},
		}, nil
	}
	return operatorProfile{}, "", kernel.Refuse(invalidCredentials, "Invalid username or password"), nil
}

func (s *Sessions) sign(admin operatorProfile, at time.Time) (string, error) {
	jti, err := uuid.NewRandom()
	if err != nil {
		return "", fmt.Errorf("create session identifier: %w", err)
	}
	payload := struct {
		Sub   uuid.UUID `json:"sub"`
		Role  string    `json:"role"`
		JTI   uuid.UUID `json:"jti"`
		IatMs int64     `json:"iatMs"`
		Iat   int64     `json:"iat"`
		Exp   int64     `json:"exp"`
	}{admin.id, admin.role, jti, at.UnixMilli(), at.Unix(), at.Unix() + int64(s.cfg.TokenTTL/time.Second)}
	encoded, err := json.Marshal(payload)
	if err != nil {
		return "", fmt.Errorf("encode operator session: %w", err)
	}
	header := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"HS256","typ":"JWT"}`))
	unsigned := header + "." + base64.RawURLEncoding.EncodeToString(encoded)
	mac := hmac.New(sha256.New, s.verifier.secret)
	_, _ = mac.Write([]byte(unsigned))
	return unsigned + "." + base64.RawURLEncoding.EncodeToString(mac.Sum(nil)), nil
}

func (s *Sessions) signOut(ctx context.Context, bearer, cookie string) error {
	now := s.verifier.clock.Now()
	for i, token := range []string{bearer, cookie} {
		if token == "" || i == 1 && token == bearer {
			continue
		}
		value, err := verifyHS256(token, s.verifier.secret, now)
		if err != nil || value.JTI == "" || !value.HasExp {
			continue
		}
		remaining := value.Exp - float64(now.Unix())
		if remaining <= 0 || remaining != math.Trunc(remaining) ||
			remaining > float64(math.MaxInt64/int64(time.Second)) {
			continue
		}
		if err := s.store.revokeOperatorSession(ctx, value.JTI, time.Duration(remaining)*time.Second); err != nil {
			return err
		}
	}
	return nil
}

func matchOperatorTOTP(secret, code string, at time.Time) (int32, bool) {
	keyText := strings.Map(func(r rune) rune {
		if r >= 'A' && r <= 'Z' || r >= '2' && r <= '7' {
			return r
		}
		return -1
	}, strings.ToUpper(secret))
	key, err := base32.StdEncoding.WithPadding(base32.NoPadding).DecodeString(keyText)
	if err != nil || len(key) == 0 {
		return 0, false
	}
	counter := at.Unix() / operatorTOTPPeriodSec
	if counter < 1 || counter >= math.MaxInt32 {
		return 0, false
	}
	for candidate := counter - 1; candidate <= counter+1; candidate++ {
		var input [8]byte
		binary.BigEndian.PutUint64(input[:], uint64(candidate))
		mac := hmac.New(sha1.New, key)
		_, _ = mac.Write(input[:])
		sum := mac.Sum(nil)
		offset := sum[len(sum)-1] & 15
		digits := (binary.BigEndian.Uint32(sum[offset:offset+4]) & 0x7fffffff) % 1000000
		if subtle.ConstantTimeCompare([]byte(fmt.Sprintf("%06d", digits)), []byte(code)) == 1 {
			return int32(candidate), true
		}
	}
	return 0, false
}
