package parity_test

import (
	"net/http"
	"testing"

	"github.com/google/uuid"
)

func checkDedicatedPreview(t *testing.T, f productAccessOperator, occupied, free, exit uuid.UUID) {
	t.Helper()
	const prefix = "/api/product-access/dedicated-nodes/"
	path := func(id string) string { return prefix + id + "/preview" }

	deleted := uuid.New()
	f.exec(`INSERT INTO nodes(id,name,address,status,heartbeat_secret,updated_at,deleted_at)
VALUES($1,$2,'192.0.2.15:3333','online',decode('00','hex'),now(),now())`, deleted, "t09-deleted-"+deleted.String())

	before := dedicatedPreviewState(t, f)
	for _, tc := range []struct {
		name, id, code string
		session        bool
		status         int
	}{
		{"anonymous", occupied.String(), "", false, http.StatusUnauthorized},
		{"malformed UUID", "not-a-uuid", "INVALID_PRODUCT_ACCESS", true, http.StatusBadRequest},
		{"noncanonical UUID", "AAAAAAAA-AAAA-4AAA-8AAA-AAAAAAAAAAAA", "INVALID_PRODUCT_ACCESS", true, http.StatusBadRequest},
		{"unknown node", uuid.NewString(), "NOT_FOUND", true, http.StatusNotFound},
		{"deleted node", deleted.String(), "NOT_FOUND", true, http.StatusNotFound},
	} {
		status, body := f.request(t, tc.session, http.MethodGet, path(tc.id), nil, f.origin)
		if status != tc.status || (tc.code != "" && body["error"] != tc.code) {
			t.Errorf("%s preview: HTTP %d, want %d and the expected error code", tc.name, status, tc.status)
		}
		if _, exposed := body["inventoryStatus"]; exposed {
			t.Errorf("%s preview returned inventory data with a refusal", tc.name)
		}
	}
	if after := dedicatedPreviewState(t, f); after != before {
		t.Fatal("refused previews changed durable state")
	}

	for range 2 {
		for _, tc := range []struct {
			name                           string
			id                             uuid.UUID
			inventory                      string
			confirmed, dedicated, cascades float64
		}{
			{"dedicated node", occupied, "ready", 1, 1, 0},
			{"neighbor transit", free, "unknown", 0, 0, 1},
			{"neighbor exit", exit, "unknown", 0, 0, 1},
		} {
			status, body := f.request(t, true, http.MethodGet, path(tc.id.String()), nil, f.origin)
			if status != http.StatusOK {
				t.Fatalf("%s preview: HTTP %d, want 200", tc.name, status)
			}
			if len(body) != 8 || body["inventoryStatus"] != tc.inventory {
				t.Fatalf("%s preview: expected exactly eight fields and %s inventory", tc.name, tc.inventory)
			}
			for key, want := range map[string]float64{
				"confirmedIPs": tc.confirmed, "sharedAddresses": 0, "otherLeases": 0,
				"dedicatedLeases": tc.dedicated, "cascades": tc.cascades, "nativeLinks": 0, "ordinaryBindings": 0,
			} {
				got, ok := body[key].(float64)
				if !ok || got != want {
					t.Errorf("%s preview: expected %s to be the number %g", tc.name, key, want)
				}
			}
		}
		if after := dedicatedPreviewState(t, f); after != before {
			t.Fatal("successful previews changed durable state")
		}
	}
}

func dedicatedPreviewState(t *testing.T, f productAccessOperator) string {
	t.Helper()
	// Compare complete rows on the isolated stand. The digest keeps the lease
	// and material values inside the database and catches same-count updates.
	var digest string
	if err := f.pool.QueryRow(f.ctx, `
SELECT md5(COALESCE(string_agg(source || ':' || data::text, E'\n' ORDER BY source, data::text), ''))
FROM (
  SELECT 'leases' AS source, to_jsonb(r) AS data FROM panel.exit_leases r
  UNION ALL SELECT 'node locks', to_jsonb(r) FROM panel.exit_lease_node_locks r
  UNION ALL SELECT 'shared candidates', to_jsonb(r) FROM panel.shared_exit_candidates r
  UNION ALL SELECT 'dedicated gates', to_jsonb(r) FROM panel.dedicated_cascade_gates r
  UNION ALL SELECT 'revisions', jsonb_build_array(id,desired_revision,applied_revision,config_changed_at) FROM nodes
  UNION ALL SELECT 'cascades', to_jsonb(r) FROM cascades r
  UNION ALL SELECT 'hops', to_jsonb(r) FROM cascade_hops r
  UNION ALL SELECT 'positions', to_jsonb(r) FROM cascade_positions r
  UNION ALL SELECT 'position nodes', to_jsonb(r) FROM cascade_position_nodes r
  UNION ALL SELECT 'directions', to_jsonb(r) FROM cascade_directions r
  UNION ALL SELECT 'direction nodes', to_jsonb(r) FROM cascade_direction_nodes r
  UNION ALL SELECT 'links', to_jsonb(r) FROM cascade_links r
  UNION ALL SELECT 'tunnels', to_jsonb(r) FROM cascade_tunnels r
  UNION ALL SELECT 'proxy GRE', to_jsonb(r) FROM panel.gre_links r
  UNION ALL SELECT 'native GRE', to_jsonb(r) FROM panel.native_gre_journal r
  UNION ALL SELECT 'jobs', to_jsonb(r) FROM panel.river_job r
) AS snapshot
`).Scan(&digest); err != nil {
		t.Fatal("could not read isolated dedicated preview state")
	}
	return digest
}
