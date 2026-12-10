package hostcreate

import (
	"context"
	"encoding/json"
	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/catalog/hostinput"
	"github.com/jackc/pgx/v5"
	"sync"
	"testing"
	"time"
)

func (f *fixture) CheckHostMovePort(context.Context, pgx.Tx, uuid.UUID, string, int32, string) error {
	if f.fail == "service" {
		return &Refusal{409, map[string]any{"error": "PORT_TAKEN_CORE_SERVICE"}}
	}
	return nil
}
func patch(t *testing.T, v map[string]any) hostinput.Update {
	t.Helper()
	b, _ := json.Marshal(v)
	p, e := hostinput.ParseUpdate(b)
	if e != nil {
		t.Fatal(e)
	}
	return p
}
func TestHostEditPortsAndFreshness(t *testing.T) {
	f := setup(t)
	ctx := t.Context()
	w := NewWriter(f.db, f)
	p := f.profile(t, "xray", nil, nil, `{"security":"reality","realityServerNames":["edge.test"]}`)
	a, err := f.create(t, p, 6001, map[string]any{"sniOverride": "edge.test"})
	if err != nil {
		t.Fatal(err)
	}
	b, err := f.create(t, p, 6001, nil)
	if err != nil {
		t.Fatal(err)
	}
	exec := func(q string, vs ...any) {
		t.Helper()
		if _, e := f.db.Exec(ctx, q, vs...); e != nil {
			t.Fatal(e)
		}
	}
	run := func(id uuid.UUID, v map[string]any) Host {
		t.Helper()
		h, e := w.Update(ctx, id, id.String(), patch(t, v))
		if e != nil {
			t.Fatal(e)
		}
		return h
	}
	fails := func(id uuid.UUID, v map[string]any, code string) {
		t.Helper()
		_, e := w.Update(ctx, id, id.String(), patch(t, v))
		refusal(t, e, code)
	}
	stamp := func(id uuid.UUID) time.Time {
		var d time.Time
		if err := f.db.QueryRow(ctx, "SELECT link_changed_at FROM hosts WHERE id=$1", id).Scan(&d); err != nil {
			t.Fatal(err)
		}
		return d
	}
	port := func(id uuid.UUID) int {
		var n int
		if e := f.db.QueryRow(ctx, "SELECT port FROM profile_node_bindings WHERE id=$1", id).Scan(&n); e != nil {
			t.Fatal(e)
		}
		return n
	}
	start := stamp(a.ID)
	same := run(a.ID, map[string]any{"bindingId": uuid.NewString(), "priority": 17})
	if same.Priority != 17 || same.BindingID != a.BindingID || !start.Equal(stamp(a.ID)) {
		t.Fatal("priority/unknown field changed link")
	}
	meta := run(a.ID, map[string]any{"remark": "new", "securityLayer": "tls", "sniOverride": "cdn.test", "serverDescription": "fixture", "alpn": []string{"h2"}})
	if meta.Remark != "new" || !stamp(a.ID).After(start) {
		t.Fatal("host metadata did not stamp link")
	}
	fails(a.ID, map[string]any{"securityLayer": "default"}, "SNI_MISMATCH")
	meta = run(a.ID, map[string]any{"securityLayer": "default", "sniOverride": nil, "serverDescription": nil, "alpn": []string{}})
	if meta.ServerDescription != nil || meta.SNIOverride != nil || meta.ALPN == nil {
		t.Fatal("nullable patch")
	}
	exec(`UPDATE profile_node_bindings SET public_host='public.test', public_port=9900,enabled=false,overrides='{"network":"kcp","unrelated":"copy-test"}' WHERE id=$1`, a.BindingID)
	split := run(a.ID, map[string]any{"port": 6101, "portMove": "host", "confirmSharedPort": true, "portOverride": 6101})
	if split.BindingID == a.BindingID || split.PortOverride != nil || port(b.BindingID) != 6001 {
		t.Fatal("one-host split changed sibling")
	}
	var copyOK bool
	if e := f.db.QueryRow(ctx, `SELECT public_host='public.test' AND public_port IS NULL AND NOT enabled AND transport='udp' AND overrides->>'unrelated'='copy-test' FROM profile_node_bindings WHERE id=$1`, split.BindingID).Scan(&copyOK); e != nil || !copyOK {
		t.Fatal("split copy", e)
	}
	// Reuse the target and remove a binding that has no remaining hosts. Its
	// public port becomes the normalized portOverride comparison.
	exec("UPDATE profile_node_bindings SET public_port=9910 WHERE id=$1", split.BindingID)
	merged := run(b.ID, map[string]any{"port": 6101, "portOverride": 9910})
	if merged.BindingID != split.BindingID || merged.PortOverride != nil {
		t.Fatal("reuse target")
	}
	var n int
	if e := f.db.QueryRow(ctx, "SELECT count(*) FROM profile_node_bindings WHERE id=$1", a.BindingID).Scan(&n); e != nil || n != 0 {
		t.Fatal("orphan binding retained")
	}
	exec("UPDATE profile_node_bindings SET public_port=port WHERE id=$1", merged.BindingID)
	f.fail = "core" // whole binding move checks sockets only
	whole := run(a.ID, map[string]any{"port": 6102, "confirmSharedPort": true})
	f.fail = ""
	if whole.BindingID != merged.BindingID || port(merged.BindingID) != 6102 {
		t.Fatal("whole binding not moved")
	}
	if e := f.db.QueryRow(ctx, "SELECT public_port IS NULL FROM profile_node_bindings WHERE id=$1", merged.BindingID).Scan(&copyOK); e != nil || !copyOK {
		t.Fatal("copied public port not dropped")
	}
	f.fail = "service"
	fails(a.ID, map[string]any{"port": 6103, "portMove": "binding"}, "PORT_TAKEN_CORE_SERVICE")
	f.fail = ""
	other := f.profile(t, "hysteria", nil, nil, "{}")
	if _, e := f.create(t, other, 6105, nil); e != nil {
		t.Fatal(e)
	}
	fails(a.ID, map[string]any{"port": 6105, "portMove": "binding"}, "PORT_TAKEN_PROFILE")
	f.fail = "queue"
	if _, err := w.Update(ctx, a.ID, a.ID.String(), patch(t, map[string]any{"port": 6110})); err == nil {
		t.Fatal("missing queue rollback")
	}
	f.fail = ""
	if e := f.db.QueryRow(ctx, "SELECT count(*) FROM profile_node_bindings WHERE node_id=$1 AND port=6110", f.node).Scan(&n); e != nil || n != 0 {
		t.Fatal("split failed rollback")
	}
	if e := w.Delete(ctx, b.ID, b.ID.String()); e != nil {
		t.Fatal(e)
	}
	alone := run(a.ID, map[string]any{"port": 6111})
	if alone.BindingID != whole.BindingID || port(alone.BindingID) != 6111 {
		t.Fatal("single host must move its existing listener")
	}
	fails(uuid.New(), map[string]any{"remark": "no"}, "NOT_FOUND")
}
func TestConcurrentHostMovesReuseOneListener(t *testing.T) {
	f := setup(t)
	p := f.profile(t, "xray", nil, nil, "{}")
	w := NewWriter(f.db, f)
	a, err := f.create(t, p, 7001, nil)
	if err != nil {
		t.Fatal(err)
	}
	b, err := f.create(t, p, 7001, nil)
	if err != nil {
		t.Fatal(err)
	}
	in := patch(t, map[string]any{"port": 7002})
	start := make(chan struct{})
	errs := make(chan error, 2)
	var wg sync.WaitGroup
	for _, id := range []uuid.UUID{a.ID, b.ID} {
		wg.Add(1)
		go func() { defer wg.Done(); <-start; _, err := w.Update(t.Context(), id, id.String(), in); errs <- err }()
	}
	close(start)
	wg.Wait()
	close(errs)
	for e := range errs {
		if e != nil {
			t.Fatal(e)
		}
	}
	f.counts(t, 1, 2, 4)
	var count int
	if e := f.db.QueryRow(t.Context(), "SELECT count(*) FROM hosts h JOIN profile_node_bindings b ON b.id=h.binding_id WHERE b.node_id=$1 AND b.port=7002", f.node).Scan(&count); e != nil || count != 2 {
		t.Fatal("partial port move", count, e)
	}
}
