package parity_test

import (
	"fmt"
	"strings"
	"testing"

	"github.com/google/uuid"
)

// TestNativeBindingUpdateRollsBackWhenRiverInsertFails installs a temporary
// trigger scoped to this test's node. It exercises the real HTTP writer while
// making only the River insert fail; the binding row and desired revision must
// therefore remain exactly as they were before the PUT.
func TestNativeBindingUpdateRollsBackWhenRiverInsertFails(t *testing.T) {
	withNativeOperator(t, func(f nativeOperator) {
		var fresh bool
		if err := f.pool.QueryRow(f.ctx, `SELECT current_database()='iceslab_node_policy_test' AND NOT EXISTS(SELECT FROM nodes) AND NOT EXISTS(SELECT FROM panel.river_job)`).Scan(&fresh); err != nil || !fresh {
			t.Fatal("requires fresh isolated queue")
		}
		node, profile := uuid.New(), uuid.New()
		f.exec(`INSERT INTO nodes(id,name,address,status,protocol,intended_engines,cores,core_versions,heartbeat_secret,updated_at)
VALUES($1,$2,'127.0.0.1:9443','online','xray',ARRAY['xray'],
       '{"cores":[{"engine":"xray","version":"26.7.27"}]}'::jsonb,
       '{"xray":"26.7.27"}'::jsonb,decode(repeat('12',32),'hex'),now())`, node, "binding-rollback-"+node.String()[:8])
		f.exec(`INSERT INTO profiles(id,name,protocol,config,updated_at)
VALUES($1,$2,'xray','{"network":"raw","security":"none","subprotocol":"vless"}'::jsonb,now())`, profile, "binding-rollback-profile-"+profile.String()[:8])
		f.cleanup(func() {
			f.exec("DELETE FROM panel.river_job WHERE kind='apply_node_inbounds' AND args->>'nodeId'=$1", node.String())
			f.exec("DELETE FROM hosts WHERE binding_id IN (SELECT id FROM profile_node_bindings WHERE node_id=$1)", node)
			f.exec("DELETE FROM profile_node_bindings WHERE node_id=$1", node)
			f.exec("DELETE FROM profiles WHERE id=$1", profile)
			f.exec("DELETE FROM nodes WHERE id=$1", node)
		})

		writer := f.token(`["bindings:write"]`, nil)
		createBody := `{"profileId":"` + profile.String() + `","nodeId":"` + node.String() + `","port":6111}`
		code, body := f.call("POST", "/api/bindings", writer, createBody)
		if code != 201 {
			t.Fatalf("create binding: status=%d", code)
		}
		bindingText, ok := body["id"].(string)
		if !ok {
			t.Fatal("missing binding id")
		}
		binding, err := uuid.Parse(bindingText)
		if err != nil {
			t.Fatal("parse created binding id", err)
		}
		assertNodeBindingQueue(t, f, node, 1, 1)

		trigger := "iceslab_test_reject_" + strings.ReplaceAll(uuid.NewString(), "-", "")
		fn := trigger + "_fn"
		// Names and node are generated UUID-derived values; no user data enters
		// this DDL. The condition cannot affect another fixture node in this DB.
		f.exec(fmt.Sprintf(`CREATE FUNCTION public.%s() RETURNS trigger
LANGUAGE plpgsql AS $fn$
BEGIN
  IF NEW.kind = 'apply_node_inbounds' AND NEW.args->>'nodeId' = '%s' THEN
    RAISE EXCEPTION 'synthetic River insert refusal' USING ERRCODE = 'P0001';
  END IF;
  RETURN NEW;
END
$fn$`, fn, node.String()))
		f.cleanup(func() { f.exec(fmt.Sprintf("DROP FUNCTION IF EXISTS public.%s()", fn)) })
		f.exec(fmt.Sprintf(`CREATE TRIGGER %s BEFORE INSERT ON panel.river_job
FOR EACH ROW EXECUTE FUNCTION public.%s()`, trigger, fn))
		f.cleanup(func() {
			f.exec(fmt.Sprintf("DROP TRIGGER IF EXISTS %s ON panel.river_job", trigger))

		})

		code, body = f.call("PUT", "/api/bindings/"+binding.String(), writer, `{"publicHost":"must-not-commit.example"}`)
		if code != 500 || body["error"] != "INTERNAL_ERROR" {
			t.Fatalf("River refusal: status=%d", code)
		}

		var publicHost *string
		var revision int64
		var jobs int
		if err := f.pool.QueryRow(f.ctx, `SELECT b.public_host,n.desired_revision,
       (SELECT count(*) FROM panel.river_job WHERE kind='apply_node_inbounds' AND args->>'nodeId'=$1)
FROM profile_node_bindings b JOIN nodes n ON n.id=b.node_id WHERE b.id=$2`, node.String(), binding).Scan(&publicHost, &revision, &jobs); err != nil {
			t.Fatal("read rollback state", err)
		}
		if publicHost != nil || revision != 1 || jobs != 1 {
			t.Fatalf("PUT partially committed: publicHost=%v revision=%d jobs=%d", publicHost, revision, jobs)
		}
		// The identical request must commit once the injected refusal is removed.
		f.exec(fmt.Sprintf("DROP TRIGGER %s ON panel.river_job", trigger))
		code, _ = f.call("PUT", "/api/bindings/"+binding.String(), writer, `{"publicHost":"must-not-commit.example"}`)
		if code != 200 {
			t.Fatalf("retry status=%d", code)
		}
		assertNodeBindingQueue(t, f, node, 2, 2)
	})
}

func TestNativeBindingCreateRollsBackWhenRiverInsertFails(t *testing.T) {
	withNativeOperator(t, func(f nativeOperator) {
		node, profile := uuid.New(), uuid.New()
		f.exec(`INSERT INTO nodes(id,name,address,status,protocol,intended_engines,cores,core_versions,heartbeat_secret,updated_at)
VALUES($1,$2,'127.0.0.1:9443','online','xray',ARRAY['xray'],
       '{"cores":[{"engine":"xray","version":"26.7.27"}]}'::jsonb,
       '{"xray":"26.7.27"}'::jsonb,decode(repeat('13',32),'hex'),now())`, node, "binding-create-rollback-"+node.String()[:8])
		f.exec(`INSERT INTO profiles(id,name,protocol,config,updated_at)
VALUES($1,$2,'xray','{"network":"raw","security":"none","subprotocol":"vless"}'::jsonb,now())`, profile, "binding-create-rollback-profile-"+profile.String()[:8])
		f.cleanup(func() {
			f.exec("DELETE FROM panel.river_job WHERE kind='apply_node_inbounds' AND args->>'nodeId'=$1", node.String())
			f.exec("DELETE FROM hosts WHERE binding_id IN (SELECT id FROM profile_node_bindings WHERE node_id=$1)", node)
			f.exec("DELETE FROM profile_node_bindings WHERE node_id=$1", node)
			f.exec("DELETE FROM profiles WHERE id=$1", profile)
			f.exec("DELETE FROM nodes WHERE id=$1", node)
		})

		trigger := "iceslab_test_reject_create_" + strings.ReplaceAll(uuid.NewString(), "-", "")
		fn := trigger + "_fn"
		f.exec(fmt.Sprintf(`CREATE FUNCTION public.%s() RETURNS trigger
LANGUAGE plpgsql AS $fn$
BEGIN
  IF NEW.kind = 'apply_node_inbounds' AND NEW.args->>'nodeId' = '%s' THEN
    RAISE EXCEPTION 'synthetic River insert refusal' USING ERRCODE = 'P0001';
  END IF;
  RETURN NEW;
END
$fn$`, fn, node.String()))
		f.exec(fmt.Sprintf(`CREATE TRIGGER %s BEFORE INSERT ON panel.river_job
FOR EACH ROW EXECUTE FUNCTION public.%s()`, trigger, fn))
		f.cleanup(func() {
			f.exec(fmt.Sprintf("DROP TRIGGER IF EXISTS %s ON panel.river_job", trigger))
			f.exec(fmt.Sprintf("DROP FUNCTION IF EXISTS public.%s()", fn))
		})

		writer := f.token(`["bindings:write"]`, nil)
		body := `{"profileId":"` + profile.String() + `","nodeId":"` + node.String() + `","port":6121}`
		if code, response := f.call("POST", "/api/bindings", writer, body); code != 500 || response["error"] != "INTERNAL_ERROR" {
			t.Fatalf("River refusal on create: status=%d body=%v", code, response)
		}
		var bindings, hosts, jobs int
		var revision int64
		if err := f.pool.QueryRow(f.ctx, `SELECT
 (SELECT count(*) FROM profile_node_bindings WHERE profile_id=$1),
 (SELECT count(*) FROM hosts h JOIN profile_node_bindings b ON b.id=h.binding_id WHERE b.profile_id=$1),
 (SELECT desired_revision FROM nodes WHERE id=$2),
 (SELECT count(*) FROM panel.river_job WHERE kind='apply_node_inbounds' AND args->>'nodeId'=$2::uuid::text)`, profile, node.String()).Scan(&bindings, &hosts, &revision, &jobs); err != nil {
			t.Fatal("read create rollback state", err)
		}
		if bindings != 0 || hosts != 0 || revision != 0 || jobs != 0 {
			t.Fatalf("create partially committed: bindings=%d hosts=%d revision=%d jobs=%d", bindings, hosts, revision, jobs)
		}

		f.exec(fmt.Sprintf("DROP TRIGGER IF EXISTS %s ON panel.river_job", trigger))
		f.exec(fmt.Sprintf("DROP FUNCTION IF EXISTS public.%s()", fn))
		code, response := f.call("POST", "/api/bindings", writer, body)
		if code != 201 {
			t.Fatalf("successful retry: status=%d body=%v", code, response)
		}
		if err := f.pool.QueryRow(f.ctx, `SELECT
 (SELECT count(*) FROM profile_node_bindings WHERE profile_id=$1),
 (SELECT count(*) FROM hosts h JOIN profile_node_bindings b ON b.id=h.binding_id WHERE b.profile_id=$1),
 (SELECT desired_revision FROM nodes WHERE id=$2),
 (SELECT count(*) FROM panel.river_job WHERE kind='apply_node_inbounds' AND args->>'nodeId'=$2::uuid::text)`, profile, node.String()).Scan(&bindings, &hosts, &revision, &jobs); err != nil {
			t.Fatal("read successful retry state", err)
		}
		if bindings != 1 || hosts != 1 || revision != 1 || jobs != 1 {
			t.Fatalf("successful retry state: bindings=%d hosts=%d revision=%d jobs=%d", bindings, hosts, revision, jobs)
		}
	})
}
