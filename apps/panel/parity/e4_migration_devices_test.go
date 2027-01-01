package parity_test

import (
	"testing"

	"github.com/google/uuid"
)

const t2714HWID = "t27-migration-device"
const t2714NewHWID = "t27-migration-new-device"

func t2714EnrollDevices(t *testing.T, f productAccessOperator, rows [2]t2714Account) [2]uuid.UUID {
	t.Helper()
	if rows[0].User == rows[1].User || rows[0].Credential == rows[1].Credential || rows[0].Credential == uuid.Nil || rows[1].Credential == uuid.Nil {
		t.Fatal("HWID fixture owners or credentials are not independent")
	}
	if rows[0].Token == "" || rows[1].Token == "" || rows[0].Source == rows[1].Source {
		t.Fatal("HWID fixture tokens or sources are not independent")
	}
	t2714AssertAccounts(t, f, rows, "active")

	for i, row := range rows {
		ports := []string{"443"}
		if i == 1 {
			ports = []string{"444"}
		}
		raw := t275AwaitSubscription(t, f, row.Token, "", func(raw string) bool { return t275RawHasOwner(raw, row.Credential, ports) })
		t275AssertRaw(t, raw, row.Credential, ports)
		if got := t275WaitDevices(t, f, row.User); len(got) != 0 {
			t.Fatal("fresh HWID fixture already has device rows")
		}
		if got := t275ReadSQLDevices(t, f, row.User); len(got) != 0 {
			t.Fatal("fresh HWID fixture already has SQL device rows")
		}
	}

	for i, row := range rows {
		ports := []string{"443"}
		if i == 1 {
			ports = []string{"444"}
		}
		t275AwaitAllowed(t, f, row.Token, t2714HWID, "Happ/2.0", row.Credential, ports)
	}

	ids := [2]uuid.UUID{}
	for i, row := range rows {
		apiRows := t275WaitDevicesExact(t, f, row.User, []string{t2714HWID})
		sqlRows := t275WaitSQLDevicesExact(t, f, row.User, []string{t2714HWID})
		if len(apiRows) != 1 || len(sqlRows) != 1 {
			t.Fatal("HWID enrollment did not produce one API and SQL row per owner")
		}
		ids[i] = t275DeviceID(t, apiRows[0])
		if _, ok := apiRows[0]["userId"]; !ok {
			t.Fatal("HWID API row omitted userId")
		}
		if ids[i] == uuid.Nil || mapString(apiRows[0], "userId") != row.User.String() || mapString(apiRows[0], "hwid") != t2714HWID || sqlRows[0].id != ids[i] || sqlRows[0].hwid != t2714HWID {
			t.Fatal("HWID API and SQL ownership or id mismatch")
		}
	}
	if ids[0] == ids[1] {
		t.Fatal("same HWID label reused one device id across owners")
	}
	for i, row := range rows {
		ports := []string{"443"}
		if i == 1 {
			ports = []string{"444"}
		}
		t275AwaitAllowed(t, f, row.Token, t2714HWID, "Happ/2.0", row.Credential, ports)
		repeatAPI := t275WaitDevicesExact(t, f, row.User, []string{t2714HWID})
		repeatSQL := t275WaitSQLDevicesExact(t, f, row.User, []string{t2714HWID})
		if len(repeatAPI) != 1 || len(repeatSQL) != 1 || t275DeviceID(t, repeatAPI[0]) != ids[i] || repeatSQL[0].id != ids[i] {
			t.Fatal("repeating the same HWID changed its device id")
		}
		t275AwaitDenied(t, f, row.Token, t2714NewHWID, "Happ/2.0", row.Credential)
		if current := t275WaitDevicesExact(t, f, row.User, []string{t2714HWID}); len(current) != 1 || t275DeviceID(t, current[0]) != ids[i] {
			t.Fatal("denied new HWID changed the API device row")
		}
		if current := t275WaitSQLDevicesExact(t, f, row.User, []string{t2714HWID}); len(current) != 1 || current[0].id != ids[i] {
			t.Fatal("denied new HWID changed the SQL device row")
		}
	}
	return ids
}

func t2714AssertDevices(t *testing.T, f productAccessOperator, rows [2]t2714Account, ids [2]uuid.UUID) {
	t.Helper()
	for i, row := range rows {
		apiRows := t275WaitDevices(t, f, row.User)
		sqlRows := t275ReadSQLDevices(t, f, row.User)
		if len(apiRows) != 1 || len(sqlRows) != 1 {
			t.Fatal("HWID device state is not exactly one API and SQL row")
		}
		for _, apiRow := range apiRows {
			id := t275DeviceID(t, apiRow)
			if _, ok := apiRow["userId"]; !ok {
				t.Fatal("HWID API row omitted userId")
			}
			if id != ids[i] || mapString(apiRow, "userId") != row.User.String() || mapString(apiRow, "hwid") != t2714HWID {
				t.Fatal("HWID API row changed owner, label, or id")
			}
		}
		for _, sqlRow := range sqlRows {
			if sqlRow.id != ids[i] || sqlRow.hwid != t2714HWID {
				t.Fatal("HWID SQL row changed owner, label, or id")
			}
		}
	}
}
