package cascades

import (
	"context"
	"errors"
	"os"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/topology/cascades/input"
)

func TestCascadeAdmissionPostgres(t *testing.T) {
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

	prefix := "gate-" + uuid.NewString()
	from, to, profile, policy := uuid.New(), uuid.New(), uuid.New(), uuid.New()
	defer func() {
		clean, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		for _, stmt := range []struct {
			query string
			args  []any
		}{
			{"DELETE FROM cascades WHERE name LIKE $1", []any{prefix + "-%"}},
			{"DELETE FROM profiles WHERE id=$1", []any{profile}},
			{"DELETE FROM route_policies WHERE id=$1", []any{policy}},
			{"DELETE FROM nodes WHERE id=ANY($1::uuid[])", []any{[]uuid.UUID{from, to}}},
		} {
			if _, err := db.Exec(clean, stmt.query, stmt.args...); err != nil {
				t.Errorf("clean gate fixture: %v", err)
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
		exec("INSERT INTO nodes(id,name,address,heartbeat_secret,updated_at) VALUES($1,$2,$3,'fixture',now())", node, node.String(), node.String()+".test")
	}
	exec("INSERT INTO profiles(id,name,protocol,config) VALUES($1,$2,'xray','{}')", profile, profile.String())
	entry, vless, ss, awg := "xray", "vless", "shadowsocks", "awg"
	in := input.Create{
		Name: prefix + "-active", Mode: "chain", Enabled: true,
		Positions:  []input.Position{{NodeIDs: []uuid.UUID{from}, EntryProtocol: &entry, LinkProtocol: &vless}},
		Directions: []input.Direction{{NodeIDs: []uuid.UUID{to}}},
	}
	writer := NewWriter(db, WriterDependencies{Effects: admissionTestEffects{}})

	in.EntryPolicyID = &policy
	var missing *EntryPolicyNotFoundError
	if id, err := writer.Create(ctx, in); id != uuid.Nil || !errors.As(err, &missing) || missing.PolicyID != policy {
		t.Fatalf("missing route policy: %v", err)
	}
	exec("INSERT INTO route_policies(id,name,ordinal,updated_at) VALUES($1,$2,(SELECT COALESCE(max(ordinal),0)+1 FROM route_policies),now())", policy, policy.String())

	exec("INSERT INTO profile_node_bindings(profile_id,node_id,port,transport) VALUES($1,$2,24000,'udp')", profile, to)
	in.Positions[0].LinkProtocol = &ss
	var port *LinkPortInUseError
	if id, err := writer.Create(ctx, in); id != uuid.Nil || !errors.As(err, &port) || len(port.Conflicts) != 1 ||
		port.Conflicts[0].NodeID != to || port.Conflicts[0].Port != 24000 || port.Conflicts[0].Transport != "udp" ||
		port.Conflicts[0].ProfileName != profile.String() {
		t.Fatalf("Shadowsocks UDP conflict: %v", err)
	}
	in.Positions[0].LinkProtocol = &vless
	in.Positions[0].LinkParams = &input.LinkParams{Underlay: &awg}
	var awgPort int
	if err := db.QueryRow(ctx, `SELECT 27000+min(idx) FROM generate_series(0,999) idx
		WHERE NOT EXISTS (SELECT 1 FROM cascade_tunnels WHERE "index"=idx)`).Scan(&awgPort); err != nil {
		t.Fatal(err)
	}
	exec("INSERT INTO profile_node_bindings(profile_id,node_id,port,transport) VALUES($1,$2,$3,'udp')", profile, to, awgPort)
	if id, err := writer.Create(ctx, in); id != uuid.Nil || !errors.As(err, &port) || len(port.Conflicts) != 1 ||
		port.Conflicts[0].Port != int32(awgPort) || port.Conflicts[0].Transport != "udp" {
		t.Fatalf("allocated AWG socket conflict: %v", err)
	}
	var saved int
	if err := db.QueryRow(ctx, "SELECT count(*) FROM cascades WHERE name=$1", in.Name).Scan(&saved); err != nil || saved != 0 {
		t.Fatalf("admission refusal wrote cascade, count=%d: %v", saved, err)
	}
	exec("UPDATE profile_node_bindings SET transport='tcp' WHERE profile_id=$1 AND port=$2", profile, awgPort)
	owner, err := writer.Create(ctx, in)
	if err != nil {
		t.Fatalf("unmatched transports must coexist: %v", err)
	}
	in.Name = prefix + "-disabled"
	var occupied *NodeInOtherCascadeError
	if id, err := writer.Create(ctx, in); id != uuid.Nil || !errors.As(err, &occupied) || occupied.CascadeID != owner {
		t.Fatalf("enabled overlap: %v", err)
	}
	in.Enabled = false
	disabled, err := writer.Create(ctx, in)
	if err != nil {
		t.Fatalf("disabled overlap: %v", err)
	}
	enable := input.Update{Create: input.Create{Enabled: true}, EnabledSet: true}
	if err := writer.UpdateFields(ctx, disabled, enable); !errors.As(err, &occupied) || occupied.CascadeID != owner {
		t.Fatalf("scalar enable bypassed ownership: %v", err)
	}
	if err := writer.UpdateFields(ctx, owner, input.Update{EnabledSet: true}); err != nil {
		t.Fatal(err)
	}
	if err := writer.UpdateFields(ctx, disabled, enable); err != nil {
		t.Fatalf("released ownership: %v", err)
	}
	if err := writer.UpdateFields(ctx, disabled, input.Update{EnabledSet: true}); err != nil {
		t.Fatal(err)
	}

	// Multiple writes can finish validating the shape before either sees the
	// other cascade. Node locks must serialize their database admission.
	in.Enabled = true
	in.Positions[0].LinkParams = nil
	start := make(chan struct{})
	errs := make(chan error, 2)
	for _, suffix := range []string{"-first", "-second"} {
		attempt := in
		attempt.Name = prefix + suffix
		go func() {
			<-start
			_, err := writer.Create(ctx, attempt)
			errs <- err
		}()
	}
	close(start)
	success, conflicts := 0, 0
	for range 2 {
		err := <-errs
		switch {
		case err == nil:
			success++
		case errors.As(err, &occupied):
			conflicts++
		default:
			t.Fatal(err)
		}
	}
	if success != 1 || conflicts != 1 {
		t.Fatalf("concurrent admission: got %d successes and %d conflicts", success, conflicts)
	}
}

type admissionTestEffects struct{}

func (admissionTestEffects) EnqueueInboundSync(context.Context, pgx.Tx, uuid.UUID) error { return nil }
