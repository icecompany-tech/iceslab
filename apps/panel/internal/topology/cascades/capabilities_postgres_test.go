package cascades

import (
	"context"
	"errors"
	"net/http"
	"os"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/topology/cascades/input"
)

func TestCascadeCapabilitiesPostgres(t *testing.T) {
	dsn := os.Getenv("PANEL_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("set PANEL_TEST_DATABASE_URL to exercise PostgreSQL")
	}
	ctx := t.Context()
	db, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal("open test database")
	}
	defer db.Close()
	from, to, outbound := uuid.New(), uuid.New(), uuid.New()
	prefix := "caps-" + uuid.NewString()
	defer func() {
		clean, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		for _, stmt := range []struct {
			query string
			arg   any
		}{
			{"DELETE FROM cascades WHERE name LIKE $1", prefix + "-%"},
			{"DELETE FROM named_outbounds WHERE id=$1", outbound},
			{"DELETE FROM nodes WHERE id=ANY($1::uuid[])", []uuid.UUID{from, to}},
		} {
			if _, err := db.Exec(clean, stmt.query, stmt.arg); err != nil {
				t.Errorf("clean capability fixture: %v", err)
			}
		}
	}()
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := db.Exec(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	for _, node := range []uuid.UUID{from, to} {
		exec("INSERT INTO nodes(id,name,address,heartbeat_secret,updated_at) VALUES($1,$2,$3,'fixture',now())",
			node, node.String(), node.String()+".test")
	}
	exec("INSERT INTO named_outbounds(id,name,type,config,updated_at) VALUES($1,$2,'freedom','{}',now())", outbound, prefix)

	const (
		xray     = `{"cores":[{"engine":"xray","version":"26.1.1"},{"engine":"singbox","installed":false}]}`
		xrayOld  = `{"cores":[{"name":"xray","engine":"singbox","version":"1.14.0"},{"name":"xray","engine":"xray","version":"25.9.4"}]}`
		xrayNew  = `{"cores":[{"name":"xray","engine":"singbox","version":"1.14.0"},{"name":"xray","engine":"xray","version":"25.9.5-vendor"}]}`
		singbox  = `{"cores":[{"engine":"singbox"}]}`
		oldAgent = `{"cores":[{"name":"xray"}]}`
		awgOff   = `{"cores":[{"engine":"singbox"},{"engine":"amneziawg","installed":false}]}`
		chain    = `{"chainEngine":"singbox","cores":[{"engine":"xray"},{"engine":"singbox","installed":false}]}`
	)
	writer := NewWriter(db, WriterDependencies{Effects: admissionTestEffects{}})
	type scenario struct {
		name, entry, cell, underlay  string
		source, target, sourceStatus string
		named, missing, enabled      bool
		outboundType                 string
		code                         string
		status                       int
	}
	for _, c := range []scenario{
		{name: "unknown-inventory"},
		{name: "legacy-inventory", cell: "hy2", target: oldAgent},
		{name: "old-receiver-xray", target: xray},
		{name: "quic-without-singbox", cell: "tuic", target: xray, code: "CELL_NOT_CARRIED", status: http.StatusConflict},
		{name: "all-rows-disabled", target: `{"cores":[{"engine":"xray","installed":false}]}`, code: "CELL_NOT_CARRIED", status: http.StatusConflict},
		{name: "chain-only-dialler", source: chain, sourceStatus: `{"running":false}`, target: xray, code: "CELL_NOT_CARRIED", status: http.StatusConflict},
		{name: "observed-running-chain", source: chain, sourceStatus: `{"running":true}`, target: xray},
		{name: "missing-awg-at-both-ends", source: awgOff, target: awgOff, underlay: "awg", code: "LINK_UNDERLAY_NOT_ON_NODE", status: http.StatusConflict},
		{name: "missing-entry-chain", source: xray, entry: "amneziawg", code: "ENTRY_CANNOT_CHAIN", status: http.StatusConflict},
		{name: "named-unknown", named: true, missing: true, code: "NAMED_OUTBOUND_NOT_FOUND", status: http.StatusBadRequest},
		{name: "named-freedom", named: true, outboundType: "freedom", code: "NAMED_OUTBOUND_TYPE_NOT_FOR_DIRECTION", status: http.StatusConflict},
		{name: "named-without-chain", named: true, outboundType: "vless", source: xray, code: "NAMED_OUTBOUND_NEEDS_CHAIN", status: http.StatusConflict},
		{name: "named-socks", named: true, outboundType: "socks", source: singbox},
		{name: "disabled-old-xray", named: true, outboundType: "vless", source: xrayOld},
		{name: "enabled-old-xray", named: true, outboundType: "vless", source: xrayOld, enabled: true, code: "ENTRY_CORE_TOO_OLD", status: http.StatusConflict},
		{name: "enabled-supported-xray", named: true, outboundType: "vless", source: xrayNew, enabled: true},
	} {
		t.Run(c.name, func(t *testing.T) {
			exec("UPDATE nodes SET cores=nullif($2,'')::jsonb,chain_status=nullif($3,'')::jsonb WHERE id=$1", from, c.source, c.sourceStatus)
			exec("UPDATE nodes SET cores=nullif($2,'')::jsonb WHERE id=$1", to, c.target)
			if c.outboundType != "" {
				exec("UPDATE named_outbounds SET type=$2 WHERE id=$1", outbound, c.outboundType)
			}
			entry, cell := c.entry, c.cell
			if entry == "" {
				entry = "xray"
			}
			if cell == "" {
				cell = "vless"
			}
			position := input.Position{NodeIDs: []uuid.UUID{from}, EntryProtocol: &entry, LinkProtocol: &cell}
			if c.underlay != "" {
				position.LinkParams = &input.LinkParams{Underlay: &c.underlay}
			}
			direction := input.Direction{NodeIDs: []uuid.UUID{to}}
			if c.named {
				id := outbound
				if c.missing {
					id = uuid.New()
				}
				direction = input.Direction{OutboundID: &id}
			}
			in := input.Create{Name: prefix + "-" + c.name, Mode: "chain", Enabled: c.enabled,
				Positions: []input.Position{position}, Directions: []input.Direction{direction}}
			id, err := writer.Create(ctx, in)
			if c.code == "" {
				if err != nil || id == uuid.Nil {
					t.Fatalf("expected cascade to be admitted: %v", err)
				}
				return
			}
			var refusal *CapabilityError
			if id != uuid.Nil || !errors.As(err, &refusal) || refusal.Status != c.status || refusal.Body["error"] != c.code {
				t.Fatalf("expected %s (%d), got %v", c.code, c.status, err)
			}
			var count int
			if err := db.QueryRow(ctx, "SELECT count(*) FROM cascades WHERE name=$1", in.Name).Scan(&count); err != nil || count != 0 {
				t.Fatalf("capability refusal wrote cascade, count=%d: %v", count, err)
			}
		})
	}

	t.Run("outbound-type-fenced-until-cascade-commit", func(t *testing.T) {
		entry, cell := "xray", "vless"
		tx, err := db.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(ctx) }()
		request, err := createTopology(uuid.New(), input.Create{Mode: "chain",
			Positions:  []input.Position{{NodeIDs: []uuid.UUID{from}, EntryProtocol: &entry, LinkProtocol: &cell}},
			Directions: []input.Direction{{OutboundID: &outbound}}})
		if err != nil {
			t.Fatal(err)
		}
		if err := (BasicGates{}).Validate(ctx, tx, request); err != nil {
			t.Fatal(err)
		}
		var target uuid.UUID
		err = db.QueryRow(ctx, "SELECT id FROM named_outbounds WHERE id=$1 FOR UPDATE NOWAIT", outbound).Scan(&target)
		var lock *pgconn.PgError
		if !errors.As(err, &lock) || lock.Code != "55P03" {
			t.Fatalf("concurrent writer could change admitted outbound: %v", err)
		}
	})
}
