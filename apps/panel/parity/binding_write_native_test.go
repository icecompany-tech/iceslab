package parity_test

import (
	"testing"

	"github.com/google/uuid"
)

func TestNativeAWG3BindingMaterial(t *testing.T) {
	withNativeOperator(t, func(f nativeOperator) {
		node, profile := uuid.New(), uuid.New()
		f.exec(`INSERT INTO nodes(id,name,address,status,protocol,intended_engines,cores,core_versions,heartbeat_secret,updated_at)
 VALUES($1,$2,'127.0.0.1:9443','online','amneziawg',ARRAY['amneziawg'],
 '{"cores":[{"engine":"amneziawg","name":"amneziawg","awgProtocol":3,"awgGenerations":[1,3]}]}'::jsonb,
 '{"amneziawg":"3.1.0"}'::jsonb,decode(repeat('13',32),'hex'),now())`, node, "awg-node-"+node.String()[:8])
		f.cleanup(func() {
			f.exec("DELETE FROM panel.river_job WHERE kind='apply_node_inbounds' AND args->>'nodeId'=$1", node.String())
			f.exec("DELETE FROM profile_node_bindings WHERE node_id=$1", node)
			f.exec("DELETE FROM profiles WHERE id=$1", profile)
			f.exec("DELETE FROM nodes WHERE id=$1", node)
		})
		f.exec(`INSERT INTO profiles(id,name,protocol,awg_protocol,config,updated_at) VALUES($1,$2,'amneziawg',3,'{}',now())`, profile, "awg-profile-"+profile.String()[:8])
		token := f.token(`["bindings:write"]`, nil)
		var previous string
		for _, port := range []string{"6101", "6102"} {
			post := `{"profileId":"` + profile.String() + `","nodeId":"` + node.String() + `","port":` + port + `}`
			code, body := f.call("POST", "/api/bindings", token, post)
			if code != 201 {
				t.Fatalf("create binding status=%d code=%v", code, body["error"])
			}
			var fingerprint string
			var valid bool
			if err := f.pool.QueryRow(f.ctx, `SELECT md5(awg3_geometry::text),octet_length(decode(awg3_geometry->>'headerProtectionKey','base64'))=32 FROM nodes WHERE id=$1`, node).Scan(&fingerprint, &valid); err != nil {
				t.Fatal(err)
			}
			if !valid || previous != "" && previous != fingerprint {
				t.Fatal("invalid or changed material")
			}
			previous = fingerprint
			if code, _ := f.call("DELETE", "/api/bindings/"+body["id"].(string), token, ""); code != 204 {
				t.Fatalf("delete status=%d", code)
			}
		}
		assertNodeBindingQueue(t, f, node, 4, 4)
	})
}

func TestNativeHysteriaBindingTLS(t *testing.T) {
	withNativeOperator(t, func(f nativeOperator) {
		node, profile := uuid.New(), uuid.New()
		f.exec(`INSERT INTO nodes(id,name,address,status,protocol,intended_engines,cores,core_versions,heartbeat_secret,updated_at)
VALUES($1,$2,'127.0.0.1:9443','online','hysteria',ARRAY['hysteria'],
'{"cores":[{"engine":"hysteria","version":"2.12.3"}]}'::jsonb,
'{"hysteria":"2.12.3"}'::jsonb,decode(repeat('11',32),'hex'),now())`, node, "hy-node-"+node.String()[:8])
		f.cleanup(func() {
			f.exec("DELETE FROM panel.river_job WHERE kind='apply_node_inbounds' AND args->>'nodeId'=$1", node.String())
			f.exec("DELETE FROM profile_node_bindings WHERE node_id=$1", node)
			f.exec("DELETE FROM profiles WHERE id=$1", profile)
			f.exec("DELETE FROM nodes WHERE id=$1", node)
		})
		f.exec(`INSERT INTO profiles(id,name,protocol,config,updated_at) VALUES($1,$2,'hysteria','{}',now())`, profile, "hy-profile-"+profile.String()[:8])
		token := f.token(`["bindings:write"]`, nil)
		var previous string
		for _, port := range []string{"6101", "6102"} {
			post := `{"profileId":"` + profile.String() + `","nodeId":"` + node.String() + `","port":` + port + `}`
			code, body := f.call("POST", "/api/bindings", token, post)
			if code != 201 {
				t.Fatalf("create binding port=%s status=%d error=%v", port, code, body["error"])
			}
			if port == "6101" {
				if code, _ := f.call("DELETE", "/api/bindings/"+body["id"].(string), token, ""); code != 204 {
					t.Fatalf("delete status=%d", code)
				}
			}
			var host, pin string
			if err := f.pool.QueryRow(f.ctx, `SELECT hysteria_tls->>'host',hysteria_tls->>'certSha256' FROM nodes WHERE id=$1`, node).Scan(&host, &pin); err != nil {
				t.Fatal(err)
			}
			if host != "127.0.0.1" || pin == "" || previous != "" && previous != pin {
				t.Fatal("missing or changed native pin")
			}
			previous = pin
		}
		assertNodeBindingQueue(t, f, node, 3, 3)
	})
}

// TestNativeBindingWrites follows both operator binding mutations through the
// real stand.  The fixture is intentionally local and leaves River jobs queued:
// this test checks the writer's transaction boundary, not agent delivery.
func TestNativeBindingWrites(t *testing.T) {
	withNativeOperator(t, func(f nativeOperator) {
		node, profile := uuid.New(), uuid.New()
		f.exec(`INSERT INTO nodes(id,name,address,status,protocol,intended_engines,cores,core_versions,heartbeat_secret,updated_at)
VALUES($1,$2,'127.0.0.1:9443','online','xray',ARRAY['xray'],
       '{"cores":[{"engine":"xray","version":"26.7.27"}]}'::jsonb,
       '{"xray":"26.7.27"}'::jsonb,decode(repeat('11',32),'hex'),now())`, node, "binding-native-"+node.String()[:8])
		f.exec(`INSERT INTO profiles(id,name,protocol,config,updated_at)
VALUES($1,$2,'xray','{"network":"raw","security":"none","subprotocol":"vless"}'::jsonb,now())`, profile, "binding-profile-"+profile.String()[:8])
		f.cleanup(func() {
			f.exec("DELETE FROM panel.river_job WHERE kind='apply_node_inbounds' AND args->>'nodeId'=$1", node.String())
			f.exec("DELETE FROM hosts WHERE binding_id IN (SELECT id FROM profile_node_bindings WHERE node_id=$1)", node)
			f.exec("DELETE FROM profile_node_bindings WHERE node_id=$1", node)
			f.exec("DELETE FROM profiles WHERE id=$1", profile)
			f.exec("DELETE FROM nodes WHERE id=$1", node)
		})

		writer := f.token(`["bindings:write"]`, nil)
		post := `{"profileId":"` + profile.String() + `","nodeId":"` + node.String() + `","port":6101}`
		putPath := func(id string) string { return "/api/bindings/" + id }

		// Validation failures must not bump the node revision or create a job.
		if code, body := f.call("POST", "/api/bindings", writer, `{"profileId":"bad","nodeId":"`+node.String()+`","port":6101}`); code != 400 || body["error"] != "VALIDATION_ERROR" {
			t.Fatalf("invalid create: status=%d", code)
		}
		if code, body := f.call("PUT", "/api/bindings/"+uuid.NewString(), writer, `{"enabled":null}`); code != 400 || body["error"] != "VALIDATION_ERROR" {
			t.Fatalf("invalid update: status=%d", code)
		}
		assertNodeBindingQueue(t, f, node, 0, 0)

		code, body := f.call("POST", "/api/bindings", writer, post)
		if code != 201 {
			t.Fatalf("create binding: status=%d", code)
		}
		bindingText, ok := body["id"].(string)
		if !ok {
			t.Fatal("create response has no id")
		}
		binding, err := uuid.Parse(bindingText)
		if err != nil || body["profileId"] != profile.String() || body["nodeId"] != node.String() || body["port"] != float64(6101) || body["transport"] != "tcp" || body["enabled"] != true {
			t.Fatal("unexpected create response")
		}
		var hosts int
		if err := f.pool.QueryRow(f.ctx, "SELECT count(*) FROM hosts WHERE binding_id=$1", binding).Scan(&hosts); err != nil || hosts != 1 {
			t.Fatalf("default host count=%d err=%v", hosts, err)
		}
		assertNodeBindingQueue(t, f, node, 1, 1)

		code, body = f.call("PUT", putPath(binding.String()), writer, `{"publicHost":"front.example","publicPort":9443,"enabled":false}`)
		if code != 200 || body["id"] != binding.String() || body["publicHost"] != "front.example" || body["publicPort"] != float64(9443) || body["enabled"] != false || body["port"] != float64(6101) || body["transport"] != "tcp" {
			t.Fatalf("unexpected update response: status=%d", code)
		}
		var publicHost *string
		var publicPort *int32
		var enabled bool
		if err := f.pool.QueryRow(f.ctx, "SELECT public_host,public_port,enabled FROM profile_node_bindings WHERE id=$1", binding).Scan(&publicHost, &publicPort, &enabled); err != nil {
			t.Fatal("read updated binding", err)
		}
		if publicHost == nil || *publicHost != "front.example" || publicPort == nil || *publicPort != 9443 || enabled {
			t.Fatalf("stored update mismatch: host=%v port=%v enabled=%v", publicHost, publicPort, enabled)
		}
		assertNodeBindingQueue(t, f, node, 2, 2)

		// A second invalid patch is still side-effect free after the successful write.
		if code, body := f.call("PUT", putPath(binding.String()), writer, `{"enabled":null}`); code != 400 || body["error"] != "VALIDATION_ERROR" {
			t.Fatalf("invalid post-update patch: status=%d", code)
		}
		assertNodeBindingQueue(t, f, node, 2, 2)
	})
}

func assertNodeBindingQueue(t *testing.T, f nativeOperator, node uuid.UUID, revision, jobs int) {
	t.Helper()
	var gotRevision, gotJobs, requested int64
	err := f.pool.QueryRow(f.ctx, `SELECT n.desired_revision,
       (SELECT count(*) FROM panel.river_job WHERE kind='apply_node_inbounds' AND args->>'nodeId'=$1),
       COALESCE((SELECT max((args->>'requestedRevision')::bigint) FROM panel.river_job WHERE queue='inbound_sync' AND kind='apply_node_inbounds' AND args->>'nodeId'=$1),0)
FROM nodes n WHERE n.id=$1::text::uuid`, node.String()).Scan(&gotRevision, &gotJobs, &requested)
	if err != nil {
		t.Fatal("read binding revision queue", err)
	}
	if gotRevision != int64(revision) || gotJobs != int64(jobs) || requested != int64(revision) {
		t.Fatalf("revision/jobs=%d/%d requested=%d want %d/%d", gotRevision, gotJobs, requested, revision, jobs)
	}
}
