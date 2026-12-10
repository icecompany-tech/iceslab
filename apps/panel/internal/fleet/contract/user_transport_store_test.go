package contract

import (
	"errors"
	"os"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// Exercise the generated SQL on the migrated column types. The temporary
// tables shadow the real targets; these markers are not usable credentials.
func TestUserTransportTargetStatus(t *testing.T) {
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
	_, err = tx.Exec(ctx, `CREATE TEMP TABLE nodes ON COMMIT DROP AS
		SELECT id,address,status,deleted_at FROM public.nodes WITH NO DATA;
		CREATE TEMP TABLE keygen_ca ON COMMIT DROP AS
		SELECT id,cert_pem,panel_client_cert_pem,panel_client_key_pem FROM public.keygen_ca WITH NO DATA;
		INSERT INTO keygen_ca VALUES(1,'root-marker','client-marker','key-marker')`)
	if err != nil {
		t.Fatal(err)
	}
	q := NewNodes(tx).store.queries
	for _, tc := range []struct {
		status           string
		deleted, allowed bool
	}{
		{"online", false, true}, {"unreachable", false, true}, {"disabled", false, false}, {"online", true, false},
	} {
		id := uuid.New()
		_, err := tx.Exec(ctx, `INSERT INTO nodes(id,address,status,deleted_at) VALUES($1,'node.example',$2,CASE WHEN $3 THEN now() END)`, id, tc.status, tc.deleted)
		if err != nil {
			t.Fatal(err)
		}
		target, err := q.UserTransportTarget(ctx, id)
		if !tc.allowed {
			if !errors.Is(err, pgx.ErrNoRows) {
				t.Fatal("returned an ineligible target")
			}
			continue
		}
		if err != nil || target.Address != "node.example" || target.CertPem != "root-marker" || target.PanelClientCertPem == nil || *target.PanelClientCertPem != "client-marker" || target.PanelClientKeyPem == nil || *target.PanelClientKeyPem != "key-marker" {
			t.Fatal("wrong target projection")
		}
	}
}
