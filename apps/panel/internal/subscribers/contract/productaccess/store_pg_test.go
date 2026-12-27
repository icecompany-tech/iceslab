package productaccess

import (
	"context"
	"errors"
	"log/slog"
	"net/url"
	"os"
	"strconv"
	"testing"

	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/schema"
	"github.com/jackc/pgx/v5/pgxpool"
)

func TestProductAccessStorePostgres(t *testing.T) {
	dsn := os.Getenv("ICESLAB_PRODUCT_STORE_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("requires a fresh loopback ICESLAB_PRODUCT_STORE_TEST_DATABASE_URL")
	}
	parsed, err := url.Parse(dsn)
	if err != nil || parsed == nil {
		t.Fatal("invalid product access database URL")
	}
	port, portErr := strconv.Atoi(parsed.Port())
	if portErr != nil || port < 1 || port > 65535 || parsed.Hostname() != "127.0.0.1" || parsed.Path != "/iceslab_product_store_test" || parsed.RawQuery != "" || parsed.Fragment != "" {
		t.Fatal("product access test requires a named loopback database without options")
	}
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	var fresh bool
	if err := pool.QueryRow(ctx, `SELECT current_database()='iceslab_product_store_test'
		AND inet_server_addr()='127.0.0.1'::inet
		AND to_regclass('public.users') IS NULL AND to_regnamespace('panel') IS NULL`).Scan(&fresh); err != nil || !fresh {
		t.Fatal("refusing a non-fresh product access database")
	}
	if err := schema.BootstrapStand(ctx, dsn, os.DirFS("../../../../db/migrations"), slog.Default()); err != nil {
		t.Fatal(err)
	}

	productID, bindingID := uuid.New(), uuid.New()
	nodeID, profileID := uuid.New(), uuid.New()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := Lock(ctx, tx); err != nil {
		_ = tx.Rollback(ctx)
		t.Fatal(err)
	}
	version, err := WriteProduct(ctx, tx, productID, 0, []Binding{{ProductID: productID, BindingID: bindingID, NodeID: nodeID, ProfileID: profileID, Active: true}})
	if err != nil || version != 1 {
		_ = tx.Rollback(ctx)
		t.Fatalf("create product: version=%d err=%v", version, err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}

	tx, err = pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	policy, err := Load(ctx, tx)
	if err != nil {
		_ = tx.Rollback(ctx)
		t.Fatal(err)
	}
	if policy.ProductVersion(productID) != 1 || !policy.Managed(bindingID) {
		_ = tx.Rollback(ctx)
		t.Fatal("durable product policy did not round-trip")
	}
	if policy.Bindings[0].Active {
		_ = tx.Rollback(ctx)
		t.Fatal("unbacked synthetic binding must fail closed")
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}

	tx, err = pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if version, err := WriteProduct(ctx, tx, productID, 1, nil); err != nil || version != 2 {
		_ = tx.Rollback(ctx)
		t.Fatalf("retire product binding: version=%d err=%v", version, err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}

	tx, err = pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	_, err = WriteProduct(ctx, tx, productID, 2, []Binding{{ProductID: productID, BindingID: bindingID, NodeID: nodeID, ProfileID: profileID, Active: true}})
	if !errors.Is(err, ErrConflict) {
		_ = tx.Rollback(ctx)
		t.Fatalf("retired binding was reusable: %v", err)
	}
	_ = tx.Rollback(ctx)
}
