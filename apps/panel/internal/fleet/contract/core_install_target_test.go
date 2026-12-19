package contract

import (
	"errors"
	"os"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

func TestLockCoreInstallTargetFencesNodeState(t *testing.T) {
	dsn := os.Getenv("PANEL_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("requires a migrated PANEL_TEST_DATABASE_URL")
	}
	ctx := t.Context()
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal("test database connection failed")
	}
	defer conn.Close(ctx)
	tx, err := conn.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err = tx.Exec(ctx, `CREATE TEMP TABLE nodes ON COMMIT DROP AS
		SELECT id,name,address,status,deleted_at FROM public.nodes WITH NO DATA`); err != nil {
		t.Fatal(err)
	}
	id := uuid.New()
	if _, err = tx.Exec(ctx, `INSERT INTO nodes(id,name,address,status) VALUES($1,'target','node.example','online')`, id); err != nil {
		t.Fatal(err)
	}
	nodes := NewNodes(tx)
	got, err := nodes.LockCoreInstallTarget(ctx, tx, id, "node.example")
	if err != nil || got.ID != id || got.Name != "target" || got.Address != "node.example" {
		t.Fatalf("target=%+v err=%v", got, err)
	}
	if _, err = nodes.LockCoreInstallTarget(ctx, tx, id, "changed.example"); !errors.Is(err, ErrCoreInstallNodeChanged) {
		t.Fatalf("expected address fence, got %v", err)
	}
	if _, err = nodes.LockCoreInstallTarget(ctx, tx, uuid.New(), ""); !errors.Is(err, ErrCoreInstallNodeNotFound) {
		t.Fatalf("expected missing refusal, got %v", err)
	}
	if _, err = tx.Exec(ctx, `UPDATE nodes SET status='disabled' WHERE id=$1`, id); err != nil {
		t.Fatal(err)
	}
	if _, err = nodes.LockCoreInstallTarget(ctx, tx, id, ""); !errors.Is(err, ErrCoreInstallNodeDisabled) {
		t.Fatalf("expected disabled refusal, got %v", err)
	}
}
