package settings

import (
	"fmt"
	"math"
	"regexp"
	"strconv"
	"strings"
	"time"
)

type OperatorSession struct {
	TokenTTL        time.Duration
	LockoutFailures int
	LockoutWindow   time.Duration
	LockoutDuration time.Duration
	SecureCookie    bool
}

// fast-jwt accepts a numeric string in milliseconds or a duration with a unit.
var tokenDuration = regexp.MustCompile(`(?i)^([0-9]*\.?[0-9]+) *(milliseconds?|ms(?:ecs?)?|s(?:ec(?:onds?|s)?)?|m(?:in(?:utes?|s)?)?|h(?:ours?|rs?)?|d(?:ays?)?|w(?:eeks?|ks?)?|y(?:ears?|rs?)?)?$`)

func sessionTTL(raw string) (time.Duration, error) {
	parts := tokenDuration.FindStringSubmatch(raw)
	if parts != nil {
		value, err := strconv.ParseFloat(parts[1], 64)
		unit := time.Millisecond
		switch suffix := strings.ToLower(parts[2]); {
		case strings.HasPrefix(suffix, "s"):
			unit = time.Second
		case suffix == "m" || strings.HasPrefix(suffix, "min"):
			unit = time.Minute
		case strings.HasPrefix(suffix, "h"):
			unit = time.Hour
		case strings.HasPrefix(suffix, "d"):
			unit = 24 * time.Hour
		case strings.HasPrefix(suffix, "w"):
			unit = 7 * 24 * time.Hour
		case strings.HasPrefix(suffix, "y"):
			unit = 8766 * time.Hour
		}
		ns := value * float64(unit)
		if err == nil && ns >= float64(time.Second) && ns < float64(math.MaxInt64) {
			return time.Duration(ns), nil
		}
	}
	return 0, fmt.Errorf("JWT_EXPIRES_IN must be a positive duration of at least one second")
}

func operatorSessionFromEnv(lookup func(string) (string, bool)) (OperatorSession, error) {
	cfg := OperatorSession{TokenTTL: 24 * time.Hour, LockoutFailures: 10, LockoutWindow: 10 * time.Minute, LockoutDuration: 5 * time.Minute}
	if mode, ok := lookup("NODE_ENV"); ok {
		switch mode {
		case "production":
			cfg.SecureCookie = true
		case "development", "test":
		default:
			return OperatorSession{}, fmt.Errorf("NODE_ENV must be development, test or production")
		}
	}
	if raw, ok := lookup("JWT_EXPIRES_IN"); ok {
		ttl, err := sessionTTL(raw)
		if err != nil {
			return OperatorSession{}, err
		}
		cfg.TokenTTL = ttl
	}
	for _, key := range []string{"LOGIN_LOCKOUT_FAILURES", "LOGIN_LOCKOUT_WINDOW_MIN", "LOGIN_LOCKOUT_DURATION_MIN"} {
		raw, ok := lookup(key)
		if !ok {
			continue
		}
		n, err := strconv.Atoi(strings.TrimSpace(raw))
		if err != nil || n < 1 {
			return OperatorSession{}, fmt.Errorf("%s must be a positive integer", key)
		}
		if key == "LOGIN_LOCKOUT_FAILURES" {
			cfg.LockoutFailures = n
			continue
		}
		if int64(n) > math.MaxInt64/int64(time.Minute) {
			return OperatorSession{}, fmt.Errorf("%s exceeds supported duration", key)
		}
		duration := time.Duration(n) * time.Minute
		if key == "LOGIN_LOCKOUT_WINDOW_MIN" {
			cfg.LockoutWindow = duration
		} else {
			cfg.LockoutDuration = duration
		}
	}
	return cfg, nil
}
