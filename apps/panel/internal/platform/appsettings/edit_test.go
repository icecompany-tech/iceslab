package appsettings_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"slices"
	"testing"

	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/appsettings"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

func TestSettingsSaveRollbackAndRepeat(t *testing.T) {
	dsn := os.Getenv("PANEL_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("requires migrated PANEL_TEST_DATABASE_URL")
	}
	ctx := t.Context()
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal("open test database")
	}
	t.Cleanup(pool.Close)
	a := "stand-settings-" + uuid.NewString()
	b := a + "-b"
	t.Cleanup(func() {
		_, e := pool.Exec(context.Background(), `DELETE FROM app_settings WHERE key IN ($1,$2)`, a, b)
		if e != nil {
			t.Error(e)
		}
	})
	read := func(key string) string {
		t.Helper()
		rows, err := appsettings.New(pool).AllValues(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return string(rows[key])
	}
	edits := []appsettings.Edit{{Key: a, Value: json.RawMessage(`{"a":1,"b":2}`)}, {Key: b, Value: json.RawMessage("null")}}
	var receipts [][]string
	log := func(_ context.Context, _ pgx.Tx, changed []string) error {
		receipts = append(receipts, slices.Clone(changed))
		return nil
	}
	if err := appsettings.Save(ctx, pool, edits, log); err != nil {
		t.Fatal(err)
	}
	edits[0].Value = json.RawMessage(`{"b":2,"a":1}`)
	if err := appsettings.Save(ctx, pool, edits, log); err != nil {
		t.Fatal(err)
	}
	if len(receipts) != 1 || !slices.Equal(receipts[0], []string{a, b}) {
		t.Fatalf("unexpected changed keys %v", receipts)
	}
	old := read(a)
	edits[0].Value = json.RawMessage("false")
	edits[1].Value = json.RawMessage("true")
	fail := func(context.Context, pgx.Tx, []string) error { return errors.New("synthetic refusal") }
	if e := appsettings.Save(ctx, pool, edits, fail); e == nil || read(a) != old || read(b) != "null" {
		t.Fatal("failed audit left partial settings")
	}
}
