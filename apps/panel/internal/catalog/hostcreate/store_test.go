package hostcreate

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/google/uuid"
	catalog "github.com/icecompany-tech/iceslab/apps/panel/internal/catalog/contract"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/catalog/hostinput"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

type fixture struct {
	db     *pgxpool.Pool
	node   uuid.UUID
	pref   string
	hidden *Hiding
	fail   string
}

func (f *fixture) NodeName(ctx context.Context, tx pgx.Tx, id uuid.UUID) (string, bool, error) {
	var name string
	e := tx.QueryRow(ctx, "select name from nodes where id=$1 and deleted_at is null for update", id).Scan(&name)
	if errors.Is(e, pgx.ErrNoRows) {
		return "", false, nil
	}
	return name, e == nil, e
}
func (f *fixture) CheckCore(context.Context, pgx.Tx, uuid.UUID, CoreProfile) error {
	if f.fail == "core" {
		return &Refusal{409, map[string]any{"error": "test-core"}}
	}
	return nil
}
func (f *fixture) CheckNewBinding(context.Context, pgx.Tx, uuid.UUID, string, CoreProfile, int32, string) error {
	if f.fail == "new" {
		return &Refusal{409, map[string]any{"error": "test-new"}}
	}
	return nil
}
func (f *fixture) HiddenByNode(_ context.Context, _ pgx.Tx, id uuid.UUID) (*Hiding, error) {
	if id != f.node {
		return nil, errors.New("unexpected cascade node")
	}
	return f.hidden, nil
}
func (f *fixture) EnqueueInboundSync(ctx context.Context, tx pgx.Tx, id uuid.UUID) error {
	if id != f.node {
		return errors.New("wrong sync target")
	}
	_, e := tx.Exec(ctx, "update nodes set desired_revision=desired_revision+1 where id=$1", id)
	if f.fail == "queue" {
		return errors.New("synthetic refusal")
	}
	return e
}
func setup(t *testing.T) *fixture {
	t.Helper()
	dsn := os.Getenv("HOST_CREATE_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("requires an isolated migrated HOST_CREATE_TEST_DATABASE_URL")
	}
	db, e := pgxpool.New(t.Context(), dsn)
	if e != nil {
		t.Fatal("open isolated database")
	}
	t.Cleanup(db.Close)
	id := uuid.New()
	f := &fixture{db: db, node: id, pref: "hc-" + id.String()}
	_, e = db.Exec(t.Context(), "insert into nodes(id,name,address,heartbeat_secret,updated_at) values($1,$2,$3,$4,now())", id, f.pref, f.pref+".invalid", []byte("synthetic"))
	if e != nil {
		t.Fatal("seed isolated node", e)
	}
	t.Cleanup(func() {
		ctx := context.Background()
		for _, q := range []string{"delete from profile_node_bindings where node_id=$1", "delete from nodes where id=$1"} {
			if _, e := db.Exec(ctx, q, id); e != nil {
				t.Error("cleanup node fixture", e)
			}
		}
		if _, e := db.Exec(ctx, "delete from profiles where starts_with(name,$1)", f.pref); e != nil {
			t.Error("cleanup profile fixture", e)
		}
	})
	return f
}
func (f *fixture) profile(t *testing.T, protocol string, engine any, generation any, cfg string) uuid.UUID {
	t.Helper()
	id := uuid.New()
	_, e := f.db.Exec(t.Context(), "insert into profiles(id,name,protocol,engine,awg_protocol,config) values($1,$2,$3,$4,$5,$6::jsonb)", id, f.pref+id.String()[:8], protocol, engine, generation, cfg)
	if e != nil {
		t.Fatal("seed profile", e)
	}
	return id
}
func (f *fixture) create(t *testing.T, id uuid.UUID, port int, opts map[string]any) (Host, error) {
	t.Helper()
	b := map[string]any{"profileId": id.String(), "nodeId": f.node.String(), "port": port}
	for k, v := range opts {
		b[k] = v
	}
	raw, e := json.Marshal(b)
	if e != nil {
		t.Fatal(e)
	}
	in, e := hostinput.Parse(raw)
	if e != nil {
		t.Fatal("schema rejected synthetic request", e)
	}
	return NewWriter(f.db, f).Create(t.Context(), in)
}
func refusal(t *testing.T, e error, code string) *Refusal {
	t.Helper()
	var r *Refusal
	if !errors.As(e, &r) || r.Body["error"] != code {
		t.Fatalf("wanted %s, got %v", code, e)
	}
	return r
}
func (f *fixture) counts(t *testing.T, b, h, n int) {
	t.Helper()
	var bb, hh, nn int
	e := f.db.QueryRow(t.Context(), `select (select count(*) from profile_node_bindings where node_id=$1),(select count(*) from hosts h join profile_node_bindings b on b.id=h.binding_id where b.node_id=$1),desired_revision from nodes where id=$1`, f.node).Scan(&bb, &hh, &nn)
	if e != nil || bb != b || hh != h || nn != n {
		t.Fatalf("bindings=%d hosts=%d effects=%d err=%v", bb, hh, nn, e)
	}
}

func TestCreateReadReuseAndRollback(t *testing.T) {
	f := setup(t)
	p := f.profile(t, "xray", nil, nil, `{"security":"reality","realityServerNames":["edge.invalid"]}`)
	f.hidden = &Hiding{uuid.New(), "fixture"}
	h, e := f.create(t, p, 443, map[string]any{"remark": "first", "portOverride": 443, "sniOverride": "edge.invalid", "alpn": []string{"h2"}, "addressOverride": "client.invalid", "serverDescription": "synthetic", "isHidden": true})
	if e != nil || h.HiddenByCascade != f.hidden || h.PortOverride != nil || h.SecurityLayer != "default" || !h.IsHidden {
		t.Fatal("first host", e)
	}
	rows, e := catalog.NewHosts(f.db).List(t.Context(), catalog.HostFilter{HostID: &h.ID})
	if e != nil || len(rows) != 1 || rows[0].ProfileID != p || rows[0].NodeID != f.node || rows[0].AddressOverride == nil || *rows[0].AddressOverride != "client.invalid" || rows[0].Alpn[0] != "h2" {
		t.Fatal("catalog readback", e)
	}
	if _, e = f.db.Exec(t.Context(), "update profile_node_bindings set public_port=8443 where id=$1", h.BindingID); e != nil {
		t.Fatal(e)
	}
	f.fail = "new"
	h2, e := f.create(t, p, 443, map[string]any{"portOverride": 8443})
	if e != nil || h2.BindingID != h.BindingID || h2.ID == h.ID || h2.PortOverride != nil {
		t.Fatal("reuse", e)
	}
	f.fail = "core"
	_, e = f.create(t, p, 443, nil)
	refusal(t, e, "test-core")
	h3, e := f.create(t, uuid.New(), 1, map[string]any{"bindingId": h.BindingID, "nodeId": uuid.New(), "portOverride": 443})
	if e != nil || h3.BindingID != h.BindingID || h3.PortOverride == nil || *h3.PortOverride != 443 {
		t.Fatal("explicit binding priority", e)
	}
	f.fail = ""
	_, e = f.create(t, p, 8443, map[string]any{"sniOverride": "other.invalid"})
	refusal(t, e, "SNI_MISMATCH")
	f.fail = "queue"
	_, e = f.create(t, p, 8443, nil)
	if e == nil {
		t.Fatal("expected queue failure")
	}
	f.counts(t, 1, 3, 3)
	f.fail = ""
	_, e = f.create(t, p, 8443, map[string]any{"securityLayer": "tls", "sniOverride": "other.invalid"})
	if e != nil {
		t.Fatal(e)
	}
	f.counts(t, 2, 4, 4)
	_, e = f.create(t, uuid.New(), 443, nil)
	refusal(t, e, "NOT_FOUND")
	_, e = f.create(t, p, 443, map[string]any{"nodeId": uuid.New()})
	refusal(t, e, "NOT_FOUND")
	absent := strings.ToUpper(uuid.NewString())
	_, e = f.create(t, p, 443, map[string]any{"bindingId": absent})
	r := refusal(t, e, "NOT_FOUND")
	if r.Error() != "Binding "+absent+" not found" {
		t.Fatal("lost original id")
	}
}

func TestSocketAndAdapterGates(t *testing.T) {
	f := setup(t)
	x := f.profile(t, "xray", nil, nil, "{}")
	_, e := f.create(t, x, 443, nil)
	if e != nil {
		t.Fatal(e)
	}
	y := f.profile(t, "naive", nil, nil, "{}")
	_, e = f.create(t, y, 443, nil)
	refusal(t, e, "PORT_TAKEN_PROFILE")
	hy := f.profile(t, "hysteria", nil, nil, "{}")
	_, e = f.create(t, hy, 443, map[string]any{"remark": "held"})
	if e != nil {
		t.Fatal("UDP beside TCP", e)
	}
	_, e = f.create(t, hy, 8443, nil)
	r := refusal(t, e, "ADAPTER_SLOT_TAKEN")
	if r.Body["heldBy"] != "held" {
		t.Fatal("heldBy")
	}
	sing := f.profile(t, "xray", "singbox", nil, `{"network":"ws"}`)
	_, e = f.create(t, sing, 1443, nil)
	refusal(t, e, "SINGBOX_XRAY_FAMILY")
	a := f.profile(t, "amneziawg", nil, nil, `{"subnet":"10.23.0.1/24"}`)
	_, e = f.create(t, a, 2000, nil)
	if e != nil {
		t.Fatal(e)
	}
	a3 := f.profile(t, "amneziawg", nil, 3, `{"subnet":"10.23.0.128/25"}`)
	_, e = f.create(t, a3, 2001, nil)
	refusal(t, e, "AWG_SUBNET_OVERLAP")
	m := f.profile(t, "mieru", nil, nil, `{"mtu":1400}`)
	mh, e := f.create(t, m, 3000, nil)
	if e != nil {
		t.Fatal(e)
	}
	if _, e = f.db.Exec(t.Context(), `update profile_node_bindings set enabled=false, overrides='{"mtu":1401}' where id=$1`, mh.BindingID); e != nil {
		t.Fatal(e)
	}
	_, e = f.create(t, m, 3001, nil)
	r = refusal(t, e, "MIERU_MTU_MISMATCH")
	if r.Body["mtu"] != float64(1401) {
		t.Fatal("missing binding override")
	}
	f.counts(t, 4, 4, 4)
}

func TestParallelHostCreate(t *testing.T) {
	f := setup(t)
	p := f.profile(t, "xray", nil, nil, "{}")
	start := make(chan struct{})
	ch := make(chan error, 2)
	for i := 0; i < 2; i++ {
		go func() { <-start; _, e := f.create(t, p, 443, nil); ch <- e }()
	}
	close(start)
	for i := 0; i < 2; i++ {
		if e := <-ch; e != nil {
			t.Fatal(e)
		}
	}
	f.counts(t, 1, 2, 2)
}
