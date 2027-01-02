package heartbeat

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/heartbeat/sqlcgen"
	"github.com/jackc/pgx/v5"
)

func TestHeartbeatStatus(t *testing.T) {
	id := uuid.New()
	key := []byte(strings.Repeat("x", 32))
	sign := func(raw string) string {
		mac := hmac.New(sha256.New, key)
		mac.Write([]byte(raw))
		return raw + "." + base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
	}
	row := sqlcgen.IdentityRow{HeartbeatSecret: key, Status: "unreachable"}
	var fault error
	calls := 0
	s := Store{lookup: func(_ context.Context, got uuid.UUID) (sqlcgen.IdentityRow, error) {
		calls++
		if got != id {
			t.Fatal("wrong node")
		}
		return row, fault
	}}
	check := func(token, want string) {
		t.Helper()
		got, status, err := s.HeartbeatStatus(t.Context(), token)
		if err != nil || status != want || (want == "invalid" && got != uuid.Nil) || (want != "invalid" && got != id) {
			t.Fatalf("status %q, want %q", status, want)
		}
	}
	for _, bad := range []string{"", sign(uuid.Nil.String()), sign("bad"), id.String() + ".bad"} {
		check(bad, "invalid")
	}
	if calls != 0 {
		t.Fatal("malformed request reached storage")
	}
	token := sign(id.String())
	check(token, "active")
	check(sign(strings.ToUpper(id.String())), "active")
	row.Status = "disabled"
	check(token, "disabled")
	row.Gone = true
	check(token, "gone")
	check(id.String()+"."+strings.Repeat("!", 43), "invalid")
	fault = pgx.ErrNoRows
	check(token, "invalid")
	fault = errors.New("private detail")
	if got, _, err := s.HeartbeatStatus(t.Context(), token); got != uuid.Nil || err == nil || strings.Contains(err.Error(), "private detail") {
		t.Fatal("lookup failure not masked")
	}
}
