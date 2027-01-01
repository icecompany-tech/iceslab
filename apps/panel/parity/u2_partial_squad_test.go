package parity_test

import (
	"net/http"
	"testing"
)

// checkHostSelectionPartialClear proves that clearing only the explicit host
// selection of a narrow squad is rejected instead of silently widening it to
// every host granted by the squad's profiles. A metadata-only rename must not
// be treated as an implicit replacement of either selection list.
func checkHostSelectionPartialClear(t *testing.T, f productAccessOperator, x hostSelectionFixture) {
	t.Helper()

	before := x.readState(t, f)
	status, body := f.request(t, true, http.MethodPut, "/api/squads/"+x.squads[0].String(),
		map[string]any{"hostIds": []string{}}, f.origin)
	ids, ok := body["squadIds"].([]any)
	if status != http.StatusConflict || body["error"] != "HOST_SELECTION_REQUIRED" || !ok ||
		len(ids) != 1 || ids[0] != x.squads[0].String() {
		t.Fatalf("partial host clear: HTTP %d (%s), want HOST_SELECTION_REQUIRED for squad %s",
			status, responseError(body), x.squads[0])
	}
	if after := x.readState(t, f); after != before {
		t.Fatal("rejected partial host clear changed catalog, grants, or queued work")
	}
	x.assertDelivery(t, f)
	x.assertPublishedScopes(t, f, false)

	before = x.readState(t, f)
	status, body = f.request(t, true, http.MethodPut, "/api/squads/"+x.squads[0].String(),
		map[string]any{
			"profileIds": []interface{}{x.profiles[0], x.profiles[1]},
			"hostIds":    []string{},
		}, f.origin)
	ids, ok = body["squadIds"].([]any)
	if status != http.StatusConflict || body["error"] != "HOST_SELECTION_REQUIRED" || !ok ||
		len(ids) != 1 || ids[0] != x.squads[0].String() {
		t.Fatalf("partial host clear with profiles: HTTP %d (%s), want HOST_SELECTION_REQUIRED for squad %s",
			status, responseError(body), x.squads[0])
	}
	if after := x.readState(t, f); after != before {
		t.Fatal("rejected partial host clear with profiles changed catalog, grants, or queued work")
	}
	x.assertDelivery(t, f)
	x.assertPublishedScopes(t, f, false)

	before = x.readState(t, f)
	status, body = f.request(t, true, http.MethodPut, "/api/squads/"+x.squads[0].String(),
		map[string]any{"name": "u2-renamed-" + x.squads[0].String()[:8]}, f.origin)
	if status != http.StatusOK {
		t.Fatalf("rename without selection lists: HTTP %d (%s)", status, responseError(body))
	}
	after := x.readState(t, f)
	after.jobs = before.jobs
	if after != before {
		t.Fatal("metadata-only rename changed catalog, grants, or queued work")
	}
	x.assertDelivery(t, f)
	x.assertPublishedScopes(t, f, false)
}
