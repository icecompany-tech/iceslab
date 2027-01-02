package coreinstall

import (
	"errors"
	"os"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	fleet "github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/contract"
)

func TestRecipeInstallPersistence(t *testing.T) {
	dsn := os.Getenv("PANEL_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("requires migrated PANEL_TEST_DATABASE_URL")
	}
	ctx := t.Context()
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	node := uuid.New()
	address := node.String() + ".invalid"
	if _, err = pool.Exec(ctx, `INSERT INTO nodes(id,name,address,domain,country_code,max_users,heartbeat_secret,updated_at)
 VALUES($1,$2,$3,$3,'NL',7,'fixture',now())`, node, node.String(), address); err != nil {
		t.Fatal(err)
	}
	defer pool.Exec(ctx, "DELETE FROM nodes WHERE id=$1", node)
	s, nodes := NewStore(pool), fleet.NewNodes(pool)
	in := BinaryCreateInput{RequestID: uuid.New(), NodeID: node, OperatorID: uuid.New(), Engine: "naive",
		Arch: "amd64", Address: address, IssuedAt: time.Now().UTC().Truncate(time.Second)}
	recipe := []byte(`{"revision":1}`)
	created, err := s.CreateRecipe(ctx, nodes, in, recipe)
	if err != nil || created.Existing || created.Ticket == "" {
		t.Fatalf("create: %v", err)
	}
	replay, err := s.CreateRecipe(ctx, nodes, in, recipe)
	if err != nil || !replay.Existing || replay.Ticket != created.Ticket || !replay.ExpiresAt.Equal(created.ExpiresAt) {
		t.Fatalf("repeat request: %v", err)
	}
	if _, err = s.CreateRecipe(ctx, nodes, in, []byte(`{"revision":2}`)); !errors.Is(err, ErrInstallIDConflict) {
		t.Fatalf("different intent: %v", err)
	}
	second := in
	second.RequestID = uuid.New()
	if _, err = s.CreateRecipe(ctx, nodes, second, recipe); !errors.Is(err, ErrInstallBusy) {
		t.Fatalf("busy node: %v", err)
	}
	history, err := s.ListNode(ctx, node, 10)
	if err != nil || len(history) != 1 || history[0].Ticket != "" || history[0].ID != in.RequestID.String() {
		t.Fatalf("installation history: %v", err)
	}
	accepted, version := true, "1.0"
	if ok, err := s.Apply(ctx, in.RequestID, Queued, false, &Patch{Accepted: &accepted, Version: &version}); err != nil || !ok {
		t.Fatalf("accept: %v", err)
	}
	empty := ""
	if ok, err := s.Apply(ctx, in.RequestID, Queued, false, &Patch{Version: &empty}); err != nil || ok {
		t.Fatalf("stale state: %v", err)
	}
	row, found, err := s.Get(ctx, node, in.RequestID)
	if err != nil || !found || !row.Accepted || row.CurrentVersion == nil || *row.CurrentVersion != version || row.Ticket != "" {
		t.Fatalf("state after stale patch: %v", err)
	}
	if ok, err := s.Apply(ctx, in.RequestID, Queued, true, &Patch{Version: &empty}); err != nil || !ok {
		t.Fatalf("clear version: %v", err)
	}
	row, found, err = s.Get(ctx, node, in.RequestID)
	if err != nil || !found || !row.Accepted || row.CurrentVersion != nil {
		t.Fatalf("nullable version: %v", err)
	}
}
