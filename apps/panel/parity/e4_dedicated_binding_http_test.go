package parity_test

import (
	"net/http"
	"testing"

	"github.com/google/uuid"
)

// These are operator requests against a healthy node. A dedicated-node
// rejection must not be mistaken for a port collision or an internal error.
func checkDedicatedBindingHTTP(t *testing.T, f productAccessOperator, node, disabled, profile uuid.UUID) {
	t.Helper()
	f.exec(`UPDATE nodes SET protocol='xray',intended_engines=ARRAY['xray'],
        cores='{"cores":[{"engine":"xray","version":"26.7.27"}]}',core_versions='{"xray":"26.7.27"}'
        WHERE id=$1`, node)
	type snapshot struct{ revision, bindings, enabled, hosts, jobs int64 }
	read := func() snapshot {
		var s snapshot
		err := f.pool.QueryRow(f.ctx, `SELECT desired_revision,
            (SELECT count(*) FROM profile_node_bindings WHERE node_id=n.id),
            (SELECT count(*) FROM profile_node_bindings WHERE node_id=n.id AND enabled),
            (SELECT count(*) FROM hosts h JOIN profile_node_bindings b ON b.id=h.binding_id WHERE b.node_id=n.id),
            (SELECT count(*) FROM panel.river_job WHERE args->>'nodeId'=n.id::text)
            FROM nodes n WHERE id=$1`, node).Scan(&s.revision, &s.bindings, &s.enabled, &s.hosts, &s.jobs)
		if err != nil || s.bindings != 1 || s.enabled != 0 {
			t.Fatal("unexpected dedicated binding state")
		}
		return s
	}
	before := read()
	reject := func(method, path string, body map[string]any) map[string]any {
		status, out := f.request(t, true, method, path, body, f.origin)
		if status != http.StatusConflict || out["error"] != "DEDICATED_NODE_CONFLICT" {
			t.Errorf("dedicated binding %s %s status=%d without explicit refusal", method, path, status)
		}
		if read() != before {
			t.Fatal("refused binding or host changed catalog, desired state or jobs")
		}
		return out
	}
	reject(http.MethodPut, "/api/bindings/"+disabled.String(), map[string]any{"enabled": true})
	reject(http.MethodPost, "/api/bindings", map[string]any{"nodeId": node, "profileId": profile, "port": 41271})
	item := map[string]any{"nodeId": node, "profileId": profile, "port": 41272, "remark": "ordinary-inbound"}
	reject(http.MethodPost, "/api/hosts", item)
	bulk := map[string]any{"items": []any{item}}
	code, out := f.request(t, true, http.MethodPost, "/api/hosts/bulk/preview", bulk, f.origin)
	if code != http.StatusOK || len(mapString(productAccessRoot(out), "planHash")) != 64 {
		t.Fatalf("dedicated bulk preview status=%d", code)
	}
	bulk["planHash"] = mapString(productAccessRoot(out), "planHash")
	answer := reject(http.MethodPost, "/api/hosts/bulk", bulk)
	if answer["index"] != float64(0) {
		t.Fatal("missing conflicting row index")
	}
}
