package profilehistory

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/catalog/profilecreate"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/catalog/profileinput"
	"github.com/jackc/pgx/v5"
	"testing"
)

type fixtureEffects struct{ fail bool }

func (f fixtureEffects) NodeName(ctx context.Context, _ pgx.Tx, _ uuid.UUID) (string, bool, error) {
	return "fixture node", true, nil
}
func (f fixtureEffects) CheckProfileCore(context.Context, pgx.Tx, uuid.UUID, string, *string, *int, bool) error {
	return nil
}
func (f fixtureEffects) EnqueueProfileUpdated(ctx context.Context, tx pgx.Tx, id uuid.UUID) error {
	_, e := tx.Exec(ctx, "INSERT INTO effect_log(kind,id) VALUES('notice',$1)", id)
	return e
}
func (f fixtureEffects) EnqueueInboundSync(ctx context.Context, tx pgx.Tx, id uuid.UUID) error {
	if f.fail {
		return errors.New("test insertion refused")
	}
	_, e := tx.Exec(ctx, "INSERT INTO effect_log(kind,id) VALUES('node',$1)", id)
	return e
}
func TestRestoreTransactionalProfile(t *testing.T) {
	s := fixture(t)
	ctx := t.Context()
	db := s.db
	run := func(q string, args ...any) {
		t.Helper()
		if _, e := db.Exec(ctx, q, args...); e != nil {
			t.Fatal(e)
		}
	}
	for _, table := range []string{"profile_node_bindings", "hosts"} {
		run("CREATE TABLE " + table + " (LIKE public." + table + " INCLUDING ALL)")
	}
	run("CREATE TABLE effect_log(kind text,id uuid)")
	profile, rival, node, bind := uuid.New(), uuid.New(), uuid.New(), uuid.New()
	prepared := func(net string) map[string]any {
		t.Helper()
		c, e := profileinput.ConfigForEdit("xray", map[string]any{"network": net, "security": "none", "subprotocol": "vless"})
		if e != nil {
			t.Fatal(e)
		}
		c, e = profilecreate.PrepareEditedConfig("xray", c, nil, true)
		if e != nil {
			t.Fatal(e)
		}
		return c
	}
	tcp, udp := prepared("raw"), prepared("kcp")
	doc := func(cfg map[string]any) map[string]any {
		return map[string]any{"name": "fixture-edit", "engine": nil, "description": nil, "awgProtocol": nil, "enabled": true, "config": profilecreate.OperatorConfig("xray", cfg)}
	}
	encoded := func(v any) []byte {
		b, e := json.Marshal(v)
		if e != nil {
			t.Fatal(e)
		}
		return b
	}
	run("INSERT INTO profiles(id,name,protocol,config) VALUES($1,'fixture-edit','xray',$3),($2,'rival','xray',$3)", profile, rival, encoded(tcp))
	run("INSERT INTO profile_revisions(profile_id,revision,kind,document) VALUES($1,1,'created',$2),($1,2,'updated',$3)", profile, encoded(doc(udp)), encoded(doc(tcp)))
	run("INSERT INTO profile_node_bindings(id,node_id,profile_id,port,transport)VALUES($1,$2,$3,444,'tcp')", bind, node, profile)
	rivalBinding := uuid.New()
	run("INSERT INTO profile_node_bindings(id,node_id,profile_id,port,transport)VALUES($1,$2,$3,444,'udp')", rivalBinding, node, rival)
	check := func(transport string, rev, count int) {
		t.Helper()
		var tr string
		var r, n int
		e := db.QueryRow(ctx, "SELECT b.transport,(SELECT max(revision) FROM profile_revisions WHERE profile_id=b.profile_id),(SELECT count(*) FROM effect_log) FROM profile_node_bindings b WHERE b.id=$1", bind).Scan(&tr, &r, &n)
		if e != nil || tr != transport || r != rev || n != count {
			t.Fatalf("state: %s %d %d, %v", tr, r, n, e)
		}
	}
	expect := func(e error, code string) {
		t.Helper()
		var v *EditRefusal
		if !errors.As(e, &v) || v.Body["error"] != code {
			t.Fatalf("want %s, got %v", code, e)
		}
	}
	_, e := s.Restore(ctx, fixtureEffects{}, profile, 1, 2, nil)
	expect(e, "TRANSPORT_MOVE_BLOCKED")
	check("tcp", 2, 0)
	run("DELETE FROM profile_node_bindings WHERE id=$1", rivalBinding)
	_, e = s.Restore(ctx, fixtureEffects{fail: true}, profile, 1, 2, nil)
	if e == nil {
		t.Fatal("sync failure ignored")
	}
	check("tcp", 2, 0)
	start := make(chan struct{})
	results := make(chan error, 2)
	for range 2 {
		go func() {
			<-start
			_, e := s.Restore(ctx, fixtureEffects{}, profile, 1, 2, &Actor{"admin", "Fixture"})
			results <- e
		}()
	}
	close(start)
	a, b := <-results, <-results
	if a == nil {
		a, b = b, a
	}
	if b != nil {
		t.Fatal("both restores failed", a, b)
	}
	expect(a, "PROFILE_REVISION_CONFLICT")
	check("udp", 3, 2)
	d, e := s.Compare(ctx, profile, 1)
	if e != nil || len(d.Changes) != 0 || d.ProtectedConfigChanged {
		t.Fatal("restore did not reproduce operator document", e)
	}
	lost, e := s.Restore(ctx, fixtureEffects{}, profile, 101, 3, nil)
	if !errors.Is(e, errMissing) || lost.CurrentRevision != 0 {
		t.Fatal("missing revision applied")
	}
	check("udp", 3, 2)
	run("UPDATE profiles SET config=jsonb_set(config,'{managedLegacyField}','true') WHERE id=$1", profile)
	_, e = s.Restore(ctx, fixtureEffects{}, profile, 2, 3, nil)
	expect(e, "PROFILE_REVISION_PROTECTED")
	check("udp", 3, 2)
	// MTProto credentials derive from a protected domain. A revision on the
	// other side of a managed-key change must not bring that credential back.
	mt := uuid.New()
	run("INSERT INTO profiles(id,name,protocol,config)VALUES($1,'mt-test','mtproto','{}')", mt)
	m := map[string]any{"name": "mt-test", "description": nil, "config": map[string]any{}, "engine": nil, "awgProtocol": nil, "enabled": true}
	run("INSERT INTO profile_revisions(profile_id,revision,kind,document,protected_version)VALUES($1,1,'created',$2,1),($1,2,'updated',$2,2)", mt, encoded(m))
	_, e = s.Restore(ctx, fixtureEffects{}, mt, 1, 2, nil)
	expect(e, "PROFILE_REVISION_PROTECTED")
	check("udp", 3, 2)
}
