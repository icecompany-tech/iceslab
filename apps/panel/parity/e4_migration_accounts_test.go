package parity_test

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"
	metering "github.com/icecompany-tech/iceslab/apps/panel/internal/metering/contract"
)

type t2714Account struct {
	User, Credential      uuid.UUID
	Source, Token         string
	PaidUntil, ResetAt    time.Time
	Limit, Used, Lifetime int64
}

func t2714LoadAccounts(t *testing.T, f productAccessOperator, group uuid.UUID) [2]t2714Account {
	t.Helper()
	const gib = int64(1 << 30)
	const systemAll = "00000000-0000-0000-0000-000000000001"
	if group == uuid.Nil || group.String() == systemAll {
		t.Fatal("migration requires an explicit fixture squad")
	}

	now := time.Now().UTC().Truncate(time.Second)
	rows := [2]t2714Account{
		{PaidUntil: now.Add(72 * time.Hour), ResetAt: time.Date(2025, 9, 16, 4, 5, 6, 0, time.UTC),
			Limit: 3 * gib, Used: 123456789, Lifetime: 765432109},
		{PaidUntil: now.Add(96 * time.Hour), ResetAt: time.Date(2025, 10, 17, 7, 8, 9, 0, time.UTC),
			Limit: 7 * gib, Used: 234567891, Lifetime: 987654321},
	}
	for i := range rows {
		rows[i].Credential = uuid.New()
		rows[i].Source = "t27-account-source-" + uuid.NewString()
		rows[i].Token = "t27-account-token-" + uuid.NewString()
	}

	emptyGroup := uuid.New()
	retryName := "t27-retry-" + uuid.NewString()
	retryToken := "t27-retry-token-" + uuid.NewString()
	retryCredential := uuid.New()
	f.cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if _, err := f.pool.Exec(ctx, "DELETE FROM users WHERE id=ANY($1::uuid[]) OR subscription_token=ANY($2::text[])",
			[]uuid.UUID{rows[0].User, rows[1].User}, []string{rows[0].Token, rows[1].Token, retryToken}); err != nil {
			t.Error("clean synthetic migration accounts")
		}
		if _, err := f.pool.Exec(ctx, "DELETE FROM groups WHERE id=$1", emptyGroup); err != nil {
			t.Error("clean empty migration squad")
		}
	})
	// Require an explicit squad at creation so the active account never joins All.
	f.exec("INSERT INTO groups(id,name,updated_at) VALUES($1,$2,now())", emptyGroup, "t27-staging-"+emptyGroup.String())

	for i := range rows {
		row := &rows[i]
		payload := map[string]any{
			"username": row.Source, "sourceId": row.Source, "subscriptionToken": row.Token,
			"vlessUuid": row.Credential.String(), "expireAt": row.PaidUntil.Format(time.RFC3339),
			"trafficLimitGb": row.Limit / gib, "trafficLimitStrategy": "no_reset",
			"enabledProtocols": []string{"xray"}, "groupIds": []uuid.UUID{emptyGroup},
		}
		code, body := f.request(t, true, http.MethodPost, "/api/users", payload, f.origin)
		id, err := uuid.Parse(mapString(body, "id"))
		if code != http.StatusCreated || err != nil || id == uuid.Nil || id == row.Credential {
			t.Fatalf("create migration account %d: HTTP %d", i+1, code)
		}
		row.User = id
		t2714AssertAccountGroup(t, f, id, emptyGroup)

		path := "/api/users/" + id.String()
		code, body = f.request(t, true, http.MethodGet, path+"/endpoints", nil, f.origin)
		endpoints, ok := body["endpoints"].([]any)
		if code != http.StatusOK || !ok || len(endpoints) != 0 {
			t.Fatalf("staged migration account %d did not have an empty endpoint list: HTTP %d", i+1, code)
		}
		code, body = f.request(t, true, http.MethodPut, path, map[string]any{
			"status": "disabled", "hwidDeviceLimit": 1, "groupIds": []uuid.UUID{group},
		}, f.origin)
		if code != http.StatusOK || mapString(body, "status") != "disabled" {
			t.Fatalf("disable migration account %d: HTTP %d", i+1, code)
		}
		t2714AssertAccountGroup(t, f, id, group)
		code, body = f.request(t, true, http.MethodGet, path+"/endpoints", nil, f.origin)
		if code != http.StatusForbidden || responseError(body) != "FORBIDDEN" || body["endpoints"] != nil {
			t.Fatalf("disabled migration account %d did not refuse endpoints: HTTP %d", i+1, code)
		}

		transfer := metering.UsageTransfer{
			UserID: id, SourceID: row.Source, Strategy: "no_reset", LimitBytes: &row.Limit,
			After: metering.MigrationUsage{UsedBytes: row.Used, LifetimeBytes: row.Lifetime, LastResetAt: &row.ResetAt},
		}
		t273CommitImport(t, f, transfer)
		t273ReplayImport(t, f, transfer)
	}
	if rows[0].User == rows[1].User || rows[0].User == rows[1].Credential || rows[1].User == rows[0].Credential ||
		rows[0].Credential == rows[1].Credential || rows[0].Source == rows[1].Source || rows[0].Token == rows[1].Token {
		t.Fatal("migration fixture did not produce distinct identities")
	}

	t2714AssertAccounts(t, f, rows, "disabled")
	var beforeUsers [2]string
	var beforeUsage [2]t273UsageState
	for i, row := range rows {
		if err := f.pool.QueryRow(f.ctx, "SELECT xmin::text FROM users WHERE id=$1", row.User).Scan(&beforeUsers[i]); err != nil {
			t.Fatal("read migration account version before source replay")
		}
		beforeUsage[i] = t273ReadUsage(t, f.pool, row.User)
	}
	code, body := f.request(t, true, http.MethodPost, "/api/users", map[string]any{
		"username": retryName, "sourceId": rows[0].Source, "subscriptionToken": retryToken,
		"vlessUuid": retryCredential.String(), "expireAt": rows[1].PaidUntil.Format(time.RFC3339),
		"trafficLimitGb": rows[1].Limit / gib, "trafficLimitStrategy": "no_reset",
		"enabledProtocols": []string{"xray"}, "groupIds": []uuid.UUID{emptyGroup},
	}, f.origin)
	if code != http.StatusConflict || responseError(body) != "SOURCE_ID_TAKEN" {
		t.Fatalf("changed source replay: HTTP %d", code)
	}
	var duplicate bool
	if err := f.pool.QueryRow(f.ctx, `SELECT EXISTS (
		SELECT FROM users WHERE username=$1 OR subscription_token=$2 OR xray_uuid=$3
	)`, retryName, retryToken, retryCredential).Scan(&duplicate); err != nil || duplicate {
		t.Fatal("source replay left a second account")
	}
	for i, row := range rows {
		var version string
		if err := f.pool.QueryRow(f.ctx, "SELECT xmin::text FROM users WHERE id=$1", row.User).Scan(&version); err != nil || version != beforeUsers[i] {
			t.Fatal("source replay rewrote an existing migration account")
		}
		if got := t273ReadUsage(t, f.pool, row.User); !t273SameUsageState(got, beforeUsage[i]) {
			t.Fatal("source replay rewrote imported usage")
		}
		t2714AssertAccountGroup(t, f, row.User, group)
	}
	t2714AssertAccounts(t, f, rows, "disabled")
	return rows
}

func t2714AssertAccountGroup(t *testing.T, f productAccessOperator, user, group uuid.UUID) {
	t.Helper()
	var exact bool
	if err := f.pool.QueryRow(f.ctx, `SELECT count(*)=1 AND count(*) FILTER (WHERE group_id=$2)=1
		FROM group_members WHERE user_id=$1`, user, group).Scan(&exact); err != nil || !exact {
		t.Fatal("migration account membership differs from the single fixture squad")
	}
}

func t2714AssertAccounts(t *testing.T, f productAccessOperator, rows [2]t2714Account, status string) {
	t.Helper()
	for _, row := range rows {
		t273AssertUserGate(t, f, row.User, status, row.Source, &row.Limit, "no_reset")
		t273AssertUserExpiry(t, f, row.User, row.PaidUntil)
		t273AssertUsage(t, f, row.User, metering.MigrationUsage{
			UsedBytes: row.Used, LifetimeBytes: row.Lifetime, LastResetAt: &row.ResetAt,
		})

		// The operator card omits the imported source and VLESS credential.
		var credential uuid.UUID
		var token string
		var hwidLimit int32
		var onlyXray, inAll bool
		if err := f.pool.QueryRow(f.ctx, `SELECT xray_uuid,subscription_token,hwid_device_limit,
			enabled_protocols::jsonb='["xray"]'::jsonb,
			EXISTS (SELECT FROM group_members WHERE user_id=users.id AND group_id='00000000-0000-0000-0000-000000000001'::uuid)
			FROM users WHERE id=$1`, row.User).Scan(&credential, &token, &hwidLimit, &onlyXray, &inAll); err != nil ||
			credential != row.Credential || token != row.Token || hwidLimit != 1 || !onlyXray || inAll {
			t.Fatal("migration account SQL identity or policy is not exact")
		}

		code, body := f.request(t, true, http.MethodGet, "/api/users/"+row.User.String(), nil, f.origin)
		protocols, ok := body["enabledProtocols"].([]any)
		if code != http.StatusOK || mapString(body, "id") != row.User.String() || mapString(body, "status") != status ||
			mapString(body, "subscriptionToken") != row.Token || mapInt64(body, "hwidDeviceLimit") != 1 ||
			!sameOptionalAPIReset(t, body["expireAt"], &row.PaidUntil) || mapString(body, "trafficLimitStrategy") != "no_reset" ||
			!sameOptionalInt64(apiInt64(body["trafficLimitBytes"]), &row.Limit) || mapInt64(body, "trafficUsedBytes") != row.Used ||
			mapInt64(body, "lifetimeTrafficBytes") != row.Lifetime || !sameOptionalAPIReset(t, body["lastTrafficResetAt"], &row.ResetAt) ||
			!ok || len(protocols) != 1 || protocols[0] != "xray" {
			t.Fatalf("migration account API projection differs: HTTP %d", code)
		}
	}
}
