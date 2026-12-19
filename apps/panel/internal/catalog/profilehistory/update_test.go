package profilehistory

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"reflect"
	"testing"

	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/catalog/profileinput"
	"github.com/jackc/pgx/v5"
)

func (fixtureEffects) ProfileUserCount(context.Context, pgx.Tx, uuid.UUID) (int, error) {
	return 0, nil
}

func TestProfileEditsAgainstFastify(t *testing.T) {
	s := fixture(t)
	ctx := t.Context()
	q := s.db
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, e := q.Exec(ctx, sql, args...); e != nil {
			t.Fatal(e)
		}
	}
	exec("CREATE TABLE profile_node_bindings (LIKE public.profile_node_bindings INCLUDING ALL)")
	exec("CREATE TABLE effect_log(kind text,id uuid)")
	load := func(p string, out any) {
		t.Helper()
		b, e := os.ReadFile("testdata/" + p)
		if e != nil {
			t.Fatal(e)
		}
		if e = json.Unmarshal(b, out); e != nil {
			t.Fatal(e)
		}
	}
	var cases [][]any
	load("edit-cases.json", &cases)
	type oracle struct {
		Protocol           string
		Restored           RestoreResult
		ProtectedPreserved bool
		History            []any
	}
	var oracleRows []oracle
	load("edit-fastify.json", &oracleRows)
	if len(oracleRows) != len(cases) {
		t.Fatal("incomplete reference")
	}
	fx := fixtureEffects{}
	for i, c := range cases {
		t.Run(c[0].(string), func(t *testing.T) {
			id, protocol := uuid.New(), c[0].(string)
			if protocol != oracleRows[i].Protocol {
				t.Fatal("oracle mismatch")
			}
			if protocol == "amneziawg" {
				a := c[1].(map[string]any)
				a["serverPrivateKey"] = "fixture-only"
				a["serverPublicKey"] = "fixture-public"
				c[2].(map[string]any)["serverPublicKey"] = "fixture-public"
			}
			exec("INSERT INTO profiles(id,name,protocol,config) VALUES($1,$2,$3,'{}')", id, "oracle-edit-"+protocol, protocol)
			protect := func() any {
				t.Helper()
				var b []byte
				if e := q.QueryRow(ctx, "SELECT config FROM profiles WHERE id=$1", id).Scan(&b); e != nil {
					t.Fatal(e)
				}
				var v map[string]any
				if json.Unmarshal(b, &v) != nil {
					t.Fatal("invalid config")
				}
				return protectedConfig(protocol, v)
			}
			var initialProtected any
			for j, body := range c[1:] {
				source := []string{"form", "console"}[j]
				ed, e := profileinput.ParseEdit(map[string]any{"config": body})
				if e != nil {
					t.Fatal("parse edit")
				}
				_, e = s.Update(ctx, fx, id, ed, nil, &source, true)
				if e != nil {
					t.Fatal(e)
				}
				if j == 0 {
					initialProtected = protect()
				}
			}
			if protocol == "shadowsocks" {
				// A refused method must leave the revision sequence and key intact.
				ed := profileinput.Edit{"config": map[string]any{"method": "2022-blake3-chacha20-poly1305"}}
				_, err := s.Update(ctx, fx, id, ed, nil, nil, true)
				var validation *profileinput.ValidationError
				if !errors.As(err, &validation) || !reflect.DeepEqual(initialProtected, protect()) {
					t.Fatal("unsupported multi-user cipher was not rejected cleanly")
				}
			}
			before := protect()
			_, e := s.Update(ctx, fx, id, profileinput.Edit{"description": nil}, nil, nil, true)
			if e != nil {
				t.Fatal(e)
			}
			r, e := s.Restore(ctx, fx, id, 2, 3, nil)
			if e != nil || r != oracleRows[i].Restored {
				t.Fatal("restore", r, e)
			}
			if keep := reflect.DeepEqual(before, protect()) && reflect.DeepEqual(initialProtected, before); keep != oracleRows[i].ProtectedPreserved {
				t.Fatal("protected values differ")
			}
			var history []byte
			e = q.QueryRow(ctx, `SELECT jsonb_agg(jsonb_build_object('revision',revision,'kind',kind,'source',source,'protectedVersion',protected_version,'restoredFrom',restored_from,'document',document) ORDER BY revision) FROM profile_revisions WHERE profile_id=$1`, id).Scan(&history)
			if e != nil {
				t.Fatal(e)
			}
			var got []any
			if json.Unmarshal(history, &got) != nil || !reflect.DeepEqual(oracleRows[i].History, got) {
				t.Fatal("operator history differs from Fastify")
			}
		})
	}
	legacy := uuid.New()
	exec(`INSERT INTO profiles(id,name,protocol,config)VALUES($1,'legacy-list','xray','["opaque"]')`, legacy)
	_, e := s.Update(ctx, fx, legacy, profileinput.Edit{"description": "rename only"}, nil, nil, true)
	if e != nil {
		t.Fatal(e)
	}
	var unchanged bool
	if e := q.QueryRow(ctx, `SELECT config='["opaque"]'::jsonb FROM profiles WHERE id=$1`, legacy).Scan(&unchanged); e != nil || !unchanged {
		t.Fatal("unrelated edit overwrote legacy data")
	}
	for _, c := range []struct {
		target, expected int32
		code             string
	}{{1, 1, "PROFILE_REVISION_CONFLICT"}, {1, 2, "PROFILE_REVISION_INCOMPATIBLE"}} {
		_, e := s.Restore(ctx, fx, legacy, c.target, c.expected, nil)
		var ref *EditRefusal
		if !errors.As(e, &ref) || ref.Body["error"] != c.code || ref.Body["currentRevision"] != int32(2) {
			t.Fatal("legacy restoration refusal incorrectly classified", e)
		}
	}
}
