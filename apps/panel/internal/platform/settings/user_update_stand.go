package settings

import (
	"errors"
	"fmt"
	"net"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/redis/go-redis/v9"
)

const userUpdateStandListen = "127.0.0.1:3181"

// UserUpdateStandDatabase reads the isolated user's writer/worker DSN. An
// explicit target keeps pgx from filling the host, port or database from PG*.
func UserUpdateStandDatabase(lookup func(string) (string, bool)) (string, error) {
	dsn, _ := lookup("ICESLAB_STAND_DATABASE_URL")
	u, err := url.Parse(dsn)
	if err != nil || (u.Scheme != "postgres" && u.Scheme != "postgresql") ||
		u.Hostname() == "" || strings.Contains(u.Host, ",") || len(u.Path) < 2 || u.Fragment != "" {
		return "", errors.New("ICESLAB_STAND_DATABASE_URL requires a PostgreSQL URL with an explicit host and database")
	}
	query, err := url.ParseQuery(u.RawQuery)
	if err != nil {
		return "", errors.New("invalid ICESLAB_STAND_DATABASE_URL query")
	}
	for _, key := range []string{"host", "hostaddr", "port", "dbname", "database", "service", "servicefile"} {
		if query.Has(key) {
			return "", errors.New("set the ICESLAB_STAND_DATABASE_URL target in the URL host and path")
		}
	}
	if u.Port() == "" {
		u.Host = net.JoinHostPort(u.Hostname(), "5432")
	}
	// Also catch an accidentally copied API target even with different credentials.
	if api, ok := lookup("DATABASE_URL"); ok {
		other, err := url.Parse(api)
		if err == nil && (other.Scheme == "postgres" || other.Scheme == "postgresql") && other.Path == u.Path {
			port := other.Port()
			if port == "" {
				port = "5432"
			}
			if sameStandPort(port, u.Port()) && sameStandHost(u.Hostname(), other.Hostname()) {
				return "", errors.New("ICESLAB_STAND_DATABASE_URL must use a database separate from DATABASE_URL")
			}
		}
	}
	return u.String(), nil
}

func sameStandPort(a, b string) bool {
	left, err := strconv.ParseUint(a, 10, 16)
	right, otherErr := strconv.ParseUint(b, 10, 16)
	return err == nil && otherErr == nil && left == right
}

func sameStandHost(a, b string) bool {
	loopback := func(s string) bool {
		ip, err := netip.ParseAddr(s)
		return strings.EqualFold(s, "localhost") || err == nil && ip.IsLoopback()
	}
	return strings.EqualFold(a, b) || loopback(a) && loopback(b)
}

// UserUpdateStandFromEnv configures the independent local user-update role.
// The API's credentials, proxy settings and upstream are never inherited.
func UserUpdateStandFromEnv(lookup func(string) (string, bool)) (Settings, error) {
	db, err := UserUpdateStandDatabase(lookup)
	if err != nil {
		return Settings{}, err
	}
	s := Settings{DatabaseURL: db, Listen: userUpdateStandListen, HoneypotBanTTL: defaultBanSeconds * time.Second}
	if address, ok := lookup("ICESLAB_STAND_LISTEN"); ok {
		bind, err := netip.ParseAddrPort(address)
		if err != nil || !bind.Addr().IsLoopback() || bind.Addr().Zone() != "" {
			return Settings{}, errors.New("ICESLAB_STAND_LISTEN must be a numeric loopback IP and port")
		}
		s.Listen = bind.String()
	}

	s.RedisURL, err = standWorkerRedis(lookup)
	if err != nil {
		return Settings{}, err
	}
	secret, _ := lookup("ICESLAB_STAND_JWT_SECRET")
	if len(secret) < minSecretLength || strings.TrimSpace(secret) == "" {
		return Settings{}, fmt.Errorf("ICESLAB_STAND_JWT_SECRET must be at least %d characters", minSecretLength)
	}
	s.JWTSecret = []byte(secret)
	origins, _ := lookup("ICESLAB_STAND_CORS_ORIGIN")
	for origin := range strings.SplitSeq(origins, ",") {
		if origin = strings.TrimSpace(origin); origin != "" {
			s.CORSOrigins = append(s.CORSOrigins, origin)
		}
	}
	return s, nil
}

// StandWorkerStores validates the two isolated stores without loading unrelated HTTP credentials.
func StandWorkerStores(lookup func(string) (string, bool)) (Settings, error) {
	db, err := UserUpdateStandDatabase(lookup)
	if err != nil {
		return Settings{}, err
	}
	redisURL, err := standWorkerRedis(lookup)
	if err != nil {
		return Settings{}, err
	}
	return Settings{DatabaseURL: db, RedisURL: redisURL}, nil
}

func standWorkerRedis(lookup func(string) (string, bool)) (string, error) {
	redisURL, _ := lookup("ICESLAB_STAND_REDIS_URL")
	target, err := url.Parse(redisURL)
	if err != nil || target.Hostname() == "" || (target.Scheme != "redis" && target.Scheme != "rediss") {
		return "", errors.New("ICESLAB_STAND_REDIS_URL requires a Redis URL with an explicit host")
	}
	standRedis, err := redis.ParseURL(redisURL)
	if err != nil {
		return "", errors.New("invalid ICESLAB_STAND_REDIS_URL")
	}
	if api, ok := lookup("REDIS_URL"); ok {
		other, err := redis.ParseURL(api)
		if err == nil && other.DB == standRedis.DB && other.Network == standRedis.Network {
			h1, p1, _ := net.SplitHostPort(other.Addr)
			h2, p2, _ := net.SplitHostPort(standRedis.Addr)
			if sameStandPort(p1, p2) && sameStandHost(h1, h2) {
				return "", errors.New("ICESLAB_STAND_REDIS_URL must use a database separate from REDIS_URL")
			}
		}
	}
	return redisURL, nil
}
