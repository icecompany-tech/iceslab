package contract

import (
	"errors"
	"net/http"
	"os"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"
)

func TestOperatorNodeReadsUseRegisteredAddressAndMTLS(t *testing.T) {
	dsn := os.Getenv("PANEL_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("requires migrated PANEL_TEST_DATABASE_URL")
	}
	ctx := t.Context()
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal("test database unavailable")
	}
	defer conn.Close(ctx)
	tx, err := conn.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `CREATE TEMP TABLE nodes ON COMMIT DROP AS SELECT address,deleted_at FROM public.nodes WITH NO DATA;
	CREATE TEMP TABLE keygen_ca ON COMMIT DROP AS SELECT id,cert_pem,panel_client_cert_pem,panel_client_key_pem FROM public.keygen_ca WITH NO DATA`); err != nil {
		t.Fatal(err)
	}
	p := newTransportTestPKI(t)
	const trace = `{"sources":[],"checks":[]}`
	var fail atomic.Bool
	address := p.serve(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" || len(r.TLS.PeerCertificates) == 0 {
			t.Error("expected mTLS GET")
		}
		if fail.Load() {
			http.Error(w, "private remote fixture", 404)
			return
		}
		switch r.URL.Path {
		case "/connLog":
			_, _ = w.Write([]byte(trace))
		case "/ufwPorts":
			_, _ = w.Write([]byte(`{"managed":true,"ports":[{"port":1337,"proto":"tcp"}]}`))
		default:
			t.Error("unexpected endpoint")
		}
	})
	if _, err := tx.Exec(ctx, `INSERT INTO nodes(address) VALUES($1)`, address); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `INSERT INTO keygen_ca VALUES(1,$1,$2,$3)`, p.ca.certPEM, p.panel.certPEM, p.panel.keyPEM); err != nil {
		t.Fatal("insert synthetic credentials")
	}
	tr := NewUserTransport(NewNodes(tx))
	defer tr.CloseIdleConnections()
	raw, err := tr.ConnLog(ctx, address)
	if err != nil || string(raw) != trace {
		t.Fatalf("conn-log: %v", err)
	}
	ports, err := tr.UfwPorts(ctx, address)
	if err != nil || !ports.Managed || len(ports.Ports) != 1 || ports.Ports[0] != (UfwPort{1337, "tcp"}) {
		t.Fatalf("ufw: %v", err)
	}
	fail.Store(true)
	_, err = tr.ConnLog(ctx, address)
	var ae *AgentError
	if !errors.As(err, &ae) || ae.Status != 404 || ae.Message != "Node "+address+" returned 404: Not Found" {
		t.Fatalf("agent refusal: %v", err)
	}
	if _, err := tx.Exec(ctx, `UPDATE nodes SET deleted_at=NOW()`); err != nil {
		t.Fatal(err)
	}
	if _, err := tr.ConnLog(ctx, address); !errors.Is(err, ErrAgentUnavailable) {
		t.Fatal("deleted target accepted")
	}
}
