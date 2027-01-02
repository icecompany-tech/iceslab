package contract

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	catalog "github.com/icecompany-tech/iceslab/apps/panel/internal/catalog/contract"
	userqueries "github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/users/sqlcgen"
)

// A nil embedded transaction makes an unexpected database call fail the test.
type unusedAWGOwnerTx struct{ pgx.Tx }

func TestLockAWGDeviceOwnerRejectsIncompleteIdentity(t *testing.T) {
	id := uuid.UUID{15: 1}
	for _, tc := range []struct {
		name       string
		tx         pgx.Tx
		owner      uuid.UUID
		telegramID int64
	}{
		{"nil transaction", nil, id, 123},
		{"nil owner", unusedAWGOwnerTx{}, uuid.Nil, 123},
		{"missing Telegram user ID", unusedAWGOwnerTx{}, id, 0},
		{"negative Telegram user ID", unusedAWGOwnerTx{}, id, -1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := LockAWGDeviceOwner(t.Context(), tc.tx, tc.owner, tc.telegramID); !errors.Is(err, ErrAWGDeviceAccessDenied) {
				t.Fatalf("expected owner identity refusal: %v", err)
			}
		})
	}
}

func TestAWGDeviceAccessRejectsMissingTransaction(t *testing.T) {
	id := uuid.UUID{15: 1}
	if err := CheckAWGDeviceAccess(t.Context(), nil, id, id, id, id); !errors.Is(err, ErrAWGDeviceAccessDenied) {
		t.Fatalf("nil transaction: %v", err)
	}
}

func TestAWGDeviceSubscriberEligibility(t *testing.T) {
	now := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	future := now.Add(time.Second)
	limit := int64(512)
	for _, tc := range []struct {
		name string
		edit func(*userqueries.LiveUsersRow)
		want bool
	}{
		{"active without legacy key", func(u *userqueries.LiveUsersRow) { u.ExpireAt = &future }, true},
		{"below quota", func(u *userqueries.LiveUsersRow) { u.TrafficLimitBytes, u.TrafficUsedBytes = &limit, limit-1 }, true},
		{"zero means unlimited", func(u *userqueries.LiveUsersRow) { u.TrafficLimitBytes, u.TrafficUsedBytes = new(int64), limit }, true},
		{"quota equality", func(u *userqueries.LiveUsersRow) { u.TrafficLimitBytes, u.TrafficUsedBytes = &limit, limit }, false},
		{"over quota", func(u *userqueries.LiveUsersRow) { u.TrafficLimitBytes, u.TrafficUsedBytes = &limit, limit+1 }, false},
		{"invalid usage", func(u *userqueries.LiveUsersRow) { u.TrafficUsedBytes = -1 }, false},
		{"invalid limit", func(u *userqueries.LiveUsersRow) { u.TrafficLimitBytes = new(int64(-1)) }, false},
		{"expired at boundary", func(u *userqueries.LiveUsersRow) { u.ExpireAt = &now }, false},
		{"revoked subscription", func(u *userqueries.LiveUsersRow) { u.SubRevokedAt = &now }, false},
		{"limited status", func(u *userqueries.LiveUsersRow) { u.Status = "limited" }, false},
		{"disabled status", func(u *userqueries.LiveUsersRow) { u.Status = "disabled" }, false},
		{"other protocol", func(u *userqueries.LiveUsersRow) { u.EnabledProtocols = []byte(`["xray"]`) }, false},
		{"malformed protocols", func(u *userqueries.LiveUsersRow) { u.EnabledProtocols = []byte(`{"amneziawg":true}`) }, false},
		{"null protocols", func(u *userqueries.LiveUsersRow) { u.EnabledProtocols = []byte("null") }, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			user := userqueries.LiveUsersRow{Status: "active", EnabledProtocols: []byte(`["amneziawg"]`)}
			tc.edit(&user)
			if awgDeviceSubscriberEligible(user, now) != tc.want {
				t.Fatal("unexpected subscriber eligibility")
			}
		})
	}
}

func TestAWGDeviceServingBinding(t *testing.T) {
	node := uuid.UUID{15: 1}
	base := catalog.ServedBinding{ID: uuid.UUID{15: 2}, ProfileID: uuid.UUID{15: 3}, NodeID: node, Protocol: "amneziawg", Port: 51820}
	for _, tc := range []struct {
		name string
		edit func([]catalog.ServedBinding)
		want bool
	}{
		{"last in generation", func(_ []catalog.ServedBinding) {}, true},
		{"other generation can share port", func(b []catalog.ServedBinding) { b[2].Port = base.Port }, true},
		{"shadowed by later binding without a host", func(b []catalog.ServedBinding) { b[2].AwgProtocol = new(int16(1)) }, false},
		{"ambiguous final port", func(b []catalog.ServedBinding) { b[0].Port = base.Port }, false},
		{"foreign profile", func(b []catalog.ServedBinding) { b[1].ProfileID = uuid.UUID{15: 8} }, false},
		{"foreign node", func(b []catalog.ServedBinding) { b[1].NodeID = uuid.UUID{15: 8} }, false},
		{"foreign binding", func(b []catalog.ServedBinding) { b[1].ID = uuid.UUID{15: 8} }, false},
		{"unsupported generation", func(b []catalog.ServedBinding) { b[1].AwgProtocol = new(int16(2)) }, false},
		{"wrong protocol", func(b []catalog.ServedBinding) { b[1].Protocol = "xray" }, false},
		{"invalid port", func(b []catalog.ServedBinding) { b[1].Port = 65536 }, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			earlier, v3 := base, base
			earlier.ID, earlier.Port = uuid.UUID{15: 4}, base.Port-1
			v3.ID, v3.Port, v3.AwgProtocol = uuid.UUID{15: 5}, base.Port+1, new(int16(3))
			bindings := []catalog.ServedBinding{earlier, base, v3}
			tc.edit(bindings)
			got, ok := awgDeviceServingBinding(bindings, base.ProfileID, base.ID, node)
			if ok != tc.want || (ok && got.ID != base.ID) {
				t.Fatal("unexpected served binding")
			}
		})
	}
}

func TestAWGDeviceNetworksAgree(t *testing.T) {
	const subnet = "10.66.66.0/24"
	for _, tc := range []struct {
		name, profile, target string
		bindings              []string
		want                  bool
	}{
		{"shared network and gateway", subnet, subnet, []string{subnet, subnet}, true},
		{"same nonstandard gateway everywhere", "10.66.66.1/24", "10.66.66.1/24", []string{"10.66.66.1/24"}, true},
		{"target changed subnet", subnet, "10.66.67.0/24", []string{subnet}, false},
		{"target changed gateway", subnet, "10.66.66.1/24", []string{subnet}, false},
		{"another binding changed prefix", subnet, subnet, []string{subnet, "10.66.66.0/23"}, false},
		{"another binding changed gateway", subnet, subnet, []string{subnet, "10.66.66.1/24"}, false},
		{"another binding null override", subnet, subnet, []string{subnet, ""}, false},
		{"no enabled bindings", subnet, subnet, nil, false},
		{"invalid profile", "", subnet, []string{subnet}, false},
		{"invalid gateway", "10.66.66.254/24", "10.66.66.254/24", []string{"10.66.66.254/24"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := catalog.ServedBinding{AWGProfileSubnet: tc.profile, AWGEffectiveSubnet: tc.target}
			if got := awgDeviceNetworksAgree(b, tc.bindings); got != tc.want {
				t.Fatal("unexpected AWG device network decision")
			}
		})
	}
}

func TestAWGDeviceAccessLockRefusals(t *testing.T) {
	id := uuid.UUID{15: 1}
	if err := LockAWGDeviceAccess(t.Context(), nil, id, id, id, id); !errors.Is(err, ErrAWGDeviceAccessDenied) {
		t.Fatalf("nil transaction: %v", err)
	}
	if got := awgDeviceAccessLockError("test", pgx.ErrNoRows); !errors.Is(got, ErrAWGDeviceAccessDenied) {
		t.Fatalf("missing row must deny access: %v", got)
	}
	if got := awgDeviceAccessLockError("test", &pgconn.PgError{Code: "55P03"}); !errors.Is(got, ErrAWGDeviceAccessBusy) {
		t.Fatalf("busy row must be retryable: %v", got)
	}
	if err := awgDeviceAccessLockError("test", context.Canceled); !errors.Is(err, context.Canceled) || errors.Is(err, ErrAWGDeviceAccessDenied) {
		t.Fatalf("unexpected cancellation classification: %v", err)
	}
}
