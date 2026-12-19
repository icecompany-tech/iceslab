package auth

import (
	"context"
	"crypto/rand"
	"encoding/base32"
	"encoding/base64"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/skip2/go-qrcode"
	"golang.org/x/crypto/bcrypt"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
)

const (
	actionRegisterOperator    = "admin.register"
	actionOperatorPassword    = "admin.password.change"
	actionEnableOperatorTOTP  = "admin.2fa.enable"
	actionDisableOperatorTOTP = "admin.2fa.disable"
)

var errOperatorNameTaken = errors.New("operator username already exists")

func hashOperatorPassword(password string) (string, error) {
	password = password[:min(len(password), 72)]
	hash, err := bcrypt.GenerateFromPassword([]byte(password), 12)
	if err != nil {
		return "", fmt.Errorf("hash operator password: %w", err)
	}
	// bcrypt's Go implementation writes $2a$, Node normally writes $2b$.
	return "$2b$" + string(hash[4:]), nil
}

func (s *Sessions) refusedAccount(ctx context.Context, row operatorLogin, action string, refusal *kernel.Refusal) (*kernel.Refusal, error) {
	if err := s.writeAccountAudit(ctx, s.store.pool, row.profile, action, refusal.Code); err != nil {
		return nil, err
	}
	return refusal, nil
}

func registrationDisabled() *kernel.Refusal {
	return kernel.Refuse("REGISTRATION_DISABLED", "Registration is allowed only when no admins exist")
}

func (s *Sessions) registerOperator(ctx context.Context, username, password string) (operatorProfile, *kernel.Refusal, error) {
	if s.cfg.RecordAccountChange == nil {
		return operatorProfile{}, nil, errors.New("operator account journal is unavailable")
	}
	open, err := s.store.operatorRegistrationOpen(ctx)
	if err != nil {
		return operatorProfile{}, nil, err
	}
	if !open {
		return operatorProfile{}, registrationDisabled(), nil
	}
	hash, err := hashOperatorPassword(password)
	if err != nil {
		return operatorProfile{}, nil, err
	}
	row, open, err := s.bootstrapOperator(ctx, username, hash, s.verifier.clock.Now())
	if errors.Is(err, errOperatorNameTaken) {
		return operatorProfile{}, kernel.Refuse("CONFLICT", fmt.Sprintf("Admin %q already exists", username)), nil
	}
	if err != nil {
		return operatorProfile{}, nil, err
	}
	if !open {
		return operatorProfile{}, registrationDisabled(), nil
	}
	return row, nil, nil
}

type twoFactorSetup struct {
	Secret string `json:"secret"`
	URI    string `json:"uri"`
	QR     string `json:"qr"`
}

func newTwoFactorSetup(username string) (twoFactorSetup, error) {
	var secretBytes [20]byte
	if _, err := rand.Read(secretBytes[:]); err != nil {
		return twoFactorSetup{}, fmt.Errorf("generate two-factor secret: %w", err)
	}
	secret := base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(secretBytes[:])
	label := strings.ReplaceAll(url.QueryEscape("Iceslab:"+username), "+", "%20")
	uri := "otpauth://totp/" + label + "?secret=" + secret + "&issuer=Iceslab&algorithm=SHA1&digits=6&period=30"
	qr, err := qrcode.New(uri, qrcode.Medium)
	if err != nil {
		return twoFactorSetup{}, fmt.Errorf("encode two-factor QR: %w", err)
	}
	bitmap := qr.Bitmap()
	var svg strings.Builder
	fmt.Fprintf(&svg, "<svg xmlns=\"http://www.w3.org/2000/svg\" width=\"124\" height=\"124\" viewBox=\"0 0 %[1]d %[1]d\" shape-rendering=\"crispEdges\"><rect width=\"100%%\" height=\"100%%\" fill=\"white\"/><path d=\"", len(bitmap))
	for y, line := range bitmap {
		for x, dark := range line {
			if dark {
				fmt.Fprintf(&svg, "M%d,%dh1v1h-1z", x, y)
			}
		}
	}
	svg.WriteString("\"/></svg>")
	return twoFactorSetup{Secret: secret, URI: uri, QR: base64.StdEncoding.EncodeToString([]byte(svg.String()))}, nil
}

func totpNotSetup() *kernel.Refusal {
	return kernel.Refuse("NOT_SETUP", "2FA is not set up")
}

func totpAlreadyEnabled() *kernel.Refusal {
	return kernel.Refuse("CONFLICT", "2FA is already enabled")
}

func (s *Sessions) prepareOperatorTOTP(ctx context.Context, id uuid.UUID) (twoFactorSetup, *kernel.Refusal, error) {
	row, found, err := s.store.operatorCredentials(ctx, id)
	if err != nil {
		return twoFactorSetup{}, nil, err
	}
	if !found {
		return twoFactorSetup{}, totpNotSetup(), nil
	}
	if row.totpEnabled {
		return twoFactorSetup{}, totpAlreadyEnabled(), nil
	}
	setup, err := newTwoFactorSetup(row.profile.username)
	if err != nil {
		return twoFactorSetup{}, nil, err
	}
	changed, err := s.store.setPendingOperatorTOTP(ctx, row, setup.Secret, s.verifier.clock.Now())
	if err != nil {
		return twoFactorSetup{}, nil, err
	}
	if !changed {
		return twoFactorSetup{}, kernel.Refuse("CONFLICT", "2FA setup changed, try again"), nil
	}
	return setup, nil, nil
}

func (s *Sessions) lockRefusal(ctx context.Context, key string) (*kernel.Refusal, error) {
	wait, err := s.store.operatorLock(ctx, key, s.cfg.LockoutFailures)
	if err != nil || wait == 0 {
		return nil, err
	}
	return &kernel.Refusal{Code: accountLocked, Message: fmt.Sprintf("Account temporarily locked. Retry in ~%ds", wait),
		Fields: map[string]any{"retryAfterSeconds": wait}}, nil
}

func (s *Sessions) credentialFailure(ctx context.Context, row operatorLogin, key, action string, refusal *kernel.Refusal) (*kernel.Refusal, error) {
	if _, err := s.store.operatorLoginFailed(ctx, key, s.cfg); err != nil {
		return nil, err
	}
	return s.refusedAccount(ctx, row, action, refusal)
}

func (s *Sessions) toggleOperatorTOTP(ctx context.Context, row operatorLogin, code string, enabled bool) (*kernel.Refusal, error) {
	action := actionDisableOperatorTOTP
	if enabled {
		action = actionEnableOperatorTOTP
	}
	switch {
	case row.totpSecret == "" || !enabled && !row.totpEnabled:
		return s.refusedAccount(ctx, row, action, totpNotSetup())
	case enabled && row.totpEnabled:
		return s.refusedAccount(ctx, row, action, totpAlreadyEnabled())
	}
	key := "auth:2fa-fail:" + row.profile.id.String()
	lock, err := s.lockRefusal(ctx, key)
	if err != nil {
		return nil, err
	}
	if lock != nil {
		return s.refusedAccount(ctx, row, action, lock)
	}
	at := s.verifier.clock.Now()
	step, matched := matchOperatorTOTP(row.totpSecret, code, at)
	badCode := kernel.Refuse(invalidTOTP, "Invalid 2FA code")
	if !matched || row.hasLastStep && step <= row.lastStep {
		return s.credentialFailure(ctx, row, key, action, badCode)
	}
	if err := s.store.clearOperatorFailures(ctx, key); err != nil {
		return nil, err
	}
	changed, err := s.setOperatorTOTP(ctx, row, step, enabled, at, action)
	if err != nil {
		return nil, err
	}
	if !changed {
		return s.refusedAccount(ctx, row, action, badCode)
	}
	return nil, nil
}

type operatorPasswordInput struct {
	current, next, code string
}

func (s *Sessions) updateOperatorPassword(ctx context.Context, row operatorLogin, in operatorPasswordInput, peer string, issued time.Duration) (*kernel.Refusal, error) {
	const action = actionOperatorPassword
	key := "auth:fail:" + peer + ":" + strings.ToLower(row.profile.username)
	lock, err := s.lockRefusal(ctx, key)
	if err != nil {
		return nil, err
	}
	if lock != nil {
		return s.refusedAccount(ctx, row, action, lock)
	}
	password := in.current[:min(len(in.current), 72)]
	if bcrypt.CompareHashAndPassword([]byte(row.passwordHash), []byte(password)) != nil {
		return s.credentialFailure(ctx, row, key, action, kernel.Refuse("INVALID_CURRENT_PASSWORD", "Current password is wrong"))
	}

	var step int32
	badCode := kernel.Refuse(invalidTOTP, "Invalid two-factor code")
	at := s.verifier.clock.Now()
	if row.totpEnabled {
		if in.code == "" {
			return s.refusedAccount(ctx, row, action, &kernel.Refusal{Code: totpRequired, Message: "Two-factor code required",
				Fields: map[string]any{"requires2fa": true}})
		}
		var matched bool
		step, matched = matchOperatorTOTP(row.totpSecret, in.code, at)
		if !matched || row.hasLastStep && step <= row.lastStep {
			return s.credentialFailure(ctx, row, key, action, badCode)
		}
	}

	if in.current == in.next {
		if row.totpEnabled {
			accepted, err := s.store.operatorLoginStillCurrent(ctx, row, step, at)
			if err != nil {
				return nil, err
			}
			if !accepted {
				return s.refusedAccount(ctx, row, action, badCode)
			}
		}
		return s.refusedAccount(ctx, row, action, kernel.Refuse("PASSWORD_UNCHANGED", "The new password is the current one"))
	}

	hash, err := hashOperatorPassword(in.next)
	if err != nil {
		return nil, err
	}
	if err := s.store.clearOperatorFailures(ctx, key); err != nil {
		return nil, err
	}
	changed, err := s.changeOperatorPassword(ctx, row, hash, step, issued)
	if err != nil {
		return nil, err
	}
	if !changed {
		// A concurrent credential mutation can invalidate either proof.
		if row.totpEnabled {
			return s.refusedAccount(ctx, row, action, badCode)
		}
		return s.refusedAccount(ctx, row, action, kernel.Refuse("INVALID_CURRENT_PASSWORD", "Current password is wrong"))
	}
	return nil, nil
}
