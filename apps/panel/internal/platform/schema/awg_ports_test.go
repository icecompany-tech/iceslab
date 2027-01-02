package schema

import (
	"context"
	"database/sql"
	"encoding/base64"
	"errors"
	"fmt"
	"net/url"
	"os"
	"strconv"
	"testing"

	"github.com/google/uuid"
	"github.com/pressly/goose/v3"
)

const awgPortsSchemaTestDatabase = "iceslab_awg_ports_test"

type awgPortFixture struct {
	LeaseID, DeviceID, NodeID uuid.UUID
	OwnerID                   uuid.UUID
	PublicIP, LocalIP         string
}

func TestAWGPortsSchemaPostgres(t *testing.T) {
	ctx := t.Context()
	dsn := os.Getenv("ICESLAB_AWG_PORTS_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("requires a fresh loopback PostgreSQL 16 database")
	}
	u, err := url.Parse(dsn)
	if err != nil || u.Scheme != "postgres" || u.Hostname() != "127.0.0.1" ||
		u.Path != "/"+awgPortsSchemaTestDatabase || u.RawQuery != "" || u.Fragment != "" {
		t.Fatal("unexpected AWG ports database target")
	}
	if port, err := strconv.ParseUint(u.Port(), 10, 16); err != nil || port == 0 {
		t.Fatal("missing AWG ports test port")
	}
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal("open AWG ports test database")
	}
	defer func() { _ = db.Close() }()
	var fresh bool
	if err := db.QueryRowContext(ctx, `SELECT current_database()=$1
		AND inet_server_addr()='127.0.0.1'::inet
		AND current_setting('server_version_num')::int BETWEEN 160000 AND 169999
		AND to_regnamespace('panel') IS NULL
		AND to_regclass('public.users') IS NULL`, awgPortsSchemaTestDatabase).Scan(&fresh); err != nil || !fresh {
		t.Fatal("refusing a non-fresh AWG ports database")
	}
	if _, err := db.ExecContext(ctx, "CREATE SCHEMA panel"); err != nil {
		t.Fatal(err)
	}
	modules, err := moduleMigrations()
	if err != nil {
		t.Fatal(err)
	}
	provider, err := providerFor(db, "provisioning", modules["provisioning"])
	if err != nil {
		t.Fatal(err)
	}
	if _, err := provider.UpTo(ctx, 17); err != nil {
		t.Fatal("apply provisioning migrations through 17:", err)
	}

	base := awgPortFixture{
		LeaseID:  uuid.MustParse("00000000-0000-4000-8000-000000000101"),
		DeviceID: uuid.MustParse("00000000-0000-4000-8000-000000000201"),
		NodeID:   uuid.MustParse("00000000-0000-4000-8000-000000000301"),
		OwnerID:  uuid.MustParse("00000000-0000-4000-8000-000000000401"),
		PublicIP: "192.0.2.101", LocalIP: "10.77.0.2",
	}
	insertAWGPortLease(t, ctx, db, base, 1)
	second := base
	second.LeaseID = uuid.MustParse("00000000-0000-4000-8000-000000000102")
	second.DeviceID = uuid.MustParse("00000000-0000-4000-8000-000000000202")
	second.PublicIP = "192.0.2.102"
	second.LocalIP = "10.77.0.3"
	insertAWGPortLease(t, ctx, db, second, 2)

	t.Run("TCP and UDP coexist", func(t *testing.T) {
		insertReservation(t, ctx, db, base, "tcp", 41000, 41000, 41000, "reserved")
		insertReservation(t, ctx, db, base, "udp", 41000, 41000, 41000, "reserved")
	})

	t.Run("different local address on same node", func(t *testing.T) {
		insertReservation(t, ctx, db, second, "tcp", 41000, 41000, 41000, "reserved")
	})

	t.Run("same local address is exclusive", func(t *testing.T) {
		third := base
		third.LeaseID, third.DeviceID, third.PublicIP = uuid.New(), uuid.New(), "192.0.2.105"
		insertAWGPortLease(t, ctx, db, third, 5)
		id := uuid.New()
		_, err := db.ExecContext(ctx, `INSERT INTO panel.awg_port_reservations
			(id,device_id,lease_id,exit_node_id,public_ip,local_ip,transport,first_port,last_port,peer_first,proof,phase,revision)
			VALUES ($1,$2,$3,$4,$5,$6,'tcp',41000,41000,41000,'{}','reserved',1)`,
			id, third.DeviceID, third.LeaseID, third.NodeID, third.PublicIP, base.LocalIP)
		if !hasSQLState(err, "23505") {
			t.Fatalf("same node/local port conflict SQLSTATE=%q err=%v", sqlState(err), err)
		}
		var count int
		if err := db.QueryRowContext(ctx, "SELECT count(*) FROM panel.awg_port_reservations WHERE id=$1", id).Scan(&count); err != nil {
			t.Fatal(err)
		}
		if count != 0 {
			t.Fatal("failed slot insert left a partial reservation")
		}
	})

	t.Run("one concurrent overlapping reservation wins", func(t *testing.T) {
		firstID, secondID := uuid.New(), uuid.New()
		results := make(chan error, 2)
		start := make(chan struct{})
		for _, id := range []uuid.UUID{firstID, secondID} {
			go func(id uuid.UUID) {
				tx, err := db.BeginTx(ctx, nil)
				if err != nil {
					results <- err
					return
				}
				defer func() { _ = tx.Rollback() }()
				<-start
				_, err = tx.ExecContext(ctx, `INSERT INTO panel.awg_port_reservations
					(id,device_id,lease_id,exit_node_id,public_ip,local_ip,transport,first_port,last_port,peer_first,proof,phase,revision)
					VALUES ($1,$2,$3,$4,$5,$6,'tcp',42000,42010,42000,'{}','reserved',1)`,
					id, base.DeviceID, base.LeaseID, base.NodeID, base.PublicIP, "10.77.0.4")
				if err == nil {
					err = tx.Commit()
				}
				results <- err
			}(id)
		}
		close(start)
		var success, conflict int
		for range 2 {
			err := <-results
			if err == nil {
				success++
			} else if hasSQLState(err, "23P01") || hasSQLState(err, "23505") {
				conflict++
			} else {
				t.Fatalf("unexpected concurrent reservation error: %v", err)
			}
		}
		if success != 1 || conflict != 1 {
			t.Fatalf("concurrent reservations: success=%d conflict=%d", success, conflict)
		}
	})

	t.Run("withdrawing holds lease until released", func(t *testing.T) {
		f := base
		f.LeaseID = uuid.MustParse("00000000-0000-4000-8000-000000000103")
		f.DeviceID = uuid.MustParse("00000000-0000-4000-8000-000000000203")
		f.PublicIP = "192.0.2.103"
		insertAWGPortLease(t, ctx, db, f, 3)
		id := insertReservation(t, ctx, db, f, "tcp", 43000, 43000, 43000, "reserved")
		if _, err := db.ExecContext(ctx, "UPDATE panel.awg_port_reservations SET phase='withdrawing',revision=2 WHERE id=$1 AND revision=1", id); err != nil {
			t.Fatal(err)
		}
		_, err := db.ExecContext(ctx, "UPDATE panel.exit_leases SET state='released' WHERE id=$1", f.LeaseID)
		if !hasSQLState(err, "55000") {
			t.Fatalf("lease released while port was withdrawing: %v", err)
		}
		if _, err := db.ExecContext(ctx, "UPDATE panel.awg_port_reservations SET phase='released',revision=3 WHERE id=$1 AND revision=2", id); err != nil {
			t.Fatal(err)
		}
		if _, err := db.ExecContext(ctx, "UPDATE panel.exit_leases SET state='released' WHERE id=$1", f.LeaseID); err != nil {
			t.Fatal("release after port cleanup:", err)
		}
	})

	t.Run("immutable lifecycle and invalid ranges", func(t *testing.T) {
		f := second
		f.LeaseID = uuid.MustParse("00000000-0000-4000-8000-000000000104")
		f.DeviceID = uuid.MustParse("00000000-0000-4000-8000-000000000204")
		f.PublicIP = "192.0.2.104"
		insertAWGPortLease(t, ctx, db, f, 4)
		bad := uuid.New()
		_, err := db.ExecContext(ctx, `INSERT INTO panel.awg_port_reservations
			(id,device_id,lease_id,exit_node_id,public_ip,local_ip,transport,first_port,last_port,peer_first,proof,phase,revision)
			VALUES ($1,$2,$3,$4,$5,$6,'tcp',44001,44000,44001,'{}','reserved',1)`,
			bad, f.DeviceID, f.LeaseID, f.NodeID, f.PublicIP, f.LocalIP)
		if !hasSQLState(err, "23514") {
			t.Fatalf("invalid range SQLSTATE=%q err=%v", sqlState(err), err)
		}
		id := insertReservation(t, ctx, db, f, "tcp", 44000, 44000, 44000, "reserved")
		for name, statement := range map[string]string{
			"identity":      "UPDATE panel.awg_port_reservations SET local_ip='10.77.0.99' WHERE id=$1",
			"revision jump": "UPDATE panel.awg_port_reservations SET revision=3,phase='applying' WHERE id=$1",
			"direct active": "UPDATE panel.awg_port_reservations SET phase='active',revision=2 WHERE id=$1",
		} {
			t.Run(name, func(t *testing.T) {
				if _, err := db.ExecContext(ctx, statement, id); !hasSQLState(err, "23514") {
					t.Fatalf("mutation SQLSTATE=%q err=%v", sqlState(err), err)
				}
			})
		}
		if _, err := db.ExecContext(ctx, "UPDATE panel.awg_port_reservations SET phase='applying',revision=2 WHERE id=$1 AND revision=1", id); err != nil {
			t.Fatal(err)
		}
		if _, err := db.ExecContext(ctx, "UPDATE panel.awg_port_reservations SET phase='active',revision=3 WHERE id=$1 AND revision=2", id); err != nil {
			t.Fatal(err)
		}
		if _, err := db.ExecContext(ctx, "UPDATE panel.awg_port_reservations SET phase='reserved',revision=4 WHERE id=$1", id); !hasSQLState(err, "23514") {
			t.Fatalf("reopen SQLSTATE=%q err=%v", sqlState(err), err)
		}
		if _, err := db.ExecContext(ctx, "UPDATE panel.awg_port_reservations SET phase='withdrawing',revision=4 WHERE id=$1 AND revision=3", id); err != nil {
			t.Fatal(err)
		}
		if _, err := db.ExecContext(ctx, "UPDATE panel.awg_port_reservations SET phase='released',revision=5 WHERE id=$1 AND revision=4", id); err != nil {
			t.Fatal(err)
		}
		if _, err := db.ExecContext(ctx, "UPDATE panel.awg_port_reservations SET phase='active',revision=6 WHERE id=$1", id); !hasSQLState(err, "23514") {
			t.Fatalf("released reopen SQLSTATE=%q err=%v", sqlState(err), err)
		}
	})

	if err := expectAWGPortsDownRefused(ctx, provider); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, "UPDATE panel.awg_port_reservations SET phase='withdrawing',revision=revision+1 WHERE phase <> 'released'"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, "UPDATE panel.awg_port_reservations SET phase='released',revision=revision+1 WHERE phase='withdrawing'"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, "UPDATE panel.exit_leases SET state='released' WHERE state <> 'released'"); err != nil {
		t.Fatal("release leases after port cleanup:", err)
	}
	if _, err := provider.Down(ctx); err != nil {
		t.Fatal("clean Down after releasing ports:", err)
	}
	if _, err := provider.UpTo(ctx, 17); err != nil {
		t.Fatal("repeat Up after clean Down:", err)
	}
}

func insertAWGPortLease(t *testing.T, ctx context.Context, db *sql.DB, f awgPortFixture, seed byte) {
	t.Helper()
	_, err := db.ExecContext(ctx, `INSERT INTO panel.awg_devices
		(device_id,owner_id,profile_id,public_key,peer_ip,owner_version)
		VALUES ($1,$2,$3,$4,$5,1)`, f.DeviceID, f.OwnerID, uuid.New(), awgPortPublicKey(seed),
		fmt.Sprintf("10.77.0.%d", seed+10))
	if err != nil {
		t.Fatal("insert AWG device:", err)
	}
	_, err = db.ExecContext(ctx, `INSERT INTO panel.exit_leases
		(id,operation_key,version,state,user_id,squad_id,pool_id,product,protocol,candidate_id,node_id,public_ip,expires_at,ttl_nanos,quarantine_nanos,request_digest,resource_scope,owner_id,candidate_weight,candidate_capacity,candidate_healthy,candidate_confirmed,candidate_state)
		VALUES ($1,$2,1,'active',$3,'','fixture','fixture','amneziawg',$4,$5,$6,now()+interval '1 hour',3600000000000,60000000000,$7,'personal',$3,1,1,true,true,'confirmed')`,
		f.LeaseID, "awg-port-"+f.LeaseID.String(), f.OwnerID, f.DeviceID, f.NodeID, f.PublicIP, fmt.Sprintf("%064x", seed))
	if err != nil {
		t.Fatal("insert AWG lease:", err)
	}
}

func insertReservation(t *testing.T, ctx context.Context, db *sql.DB, f awgPortFixture, transport string, first, last, peer int, phase string) uuid.UUID {
	t.Helper()
	id := uuid.New()
	_, err := db.ExecContext(ctx, `INSERT INTO panel.awg_port_reservations
		(id,device_id,lease_id,exit_node_id,public_ip,local_ip,transport,first_port,last_port,peer_first,proof,phase,revision)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,'{}',$11,1)`,
		id, f.DeviceID, f.LeaseID, f.NodeID, f.PublicIP, f.LocalIP, transport, first, last, peer, phase)
	if err != nil {
		t.Fatal("insert AWG port reservation:", err)
	}
	return id
}

func awgPortPublicKey(seed byte) string {
	raw := make([]byte, 32)
	raw[0] = seed
	return base64.StdEncoding.EncodeToString(raw)
}

func expectAWGPortsDownRefused(ctx context.Context, provider interface {
	Down(context.Context) (*goose.MigrationResult, error)
}) error {
	_, err := provider.Down(ctx)
	if err == nil {
		return errors.New("live AWG port reservations did not block Down")
	}
	if !hasSQLState(err, "55000") {
		return fmt.Errorf("Down SQLSTATE=%q, want 55000: %w", sqlState(err), err)
	}
	return nil
}
