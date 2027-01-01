package hostcreate

import (
	"errors"
	"fmt"
	"net/http"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
)

func TestDedicatedNodeBindingBulkRefusal(t *testing.T) {
	const dedicated = "dedicated_node_binding_conflict"
	const port = "profile_node_bindings_node_id_port_transport_key"

	for _, tc := range []struct {
		name, state, constraint, wantCode string
		wantStatus                        int
	}{
		{"dedicated node", "23505", dedicated, "DEDICATED_NODE_CONFLICT", http.StatusConflict},
		{"ordinary port constraint", "23505", port, "INTERNAL_ERROR", http.StatusInternalServerError},
		{"AWG port constraint", "23505", "awg_port_listener_conflict", "INTERNAL_ERROR", http.StatusInternalServerError},
		{"other dedicated constraint", "23505", "dedicated_node_cascade_conflict", "INTERNAL_ERROR", http.StatusInternalServerError},
		{"serialization failure", "40001", dedicated, "", 0},
		{"wrong state", "23514", dedicated, "INTERNAL_ERROR", http.StatusInternalServerError},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pg := &pgconn.PgError{
				Code: tc.state, ConstraintName: tc.constraint,
				Message: "synthetic private diagnostic", Detail: "synthetic private diagnostic",
			}
			raw := fmt.Errorf("materialize binding: %w", pg)
			refusal := DedicatedNodeBindingRefusal(raw)
			if tc.wantCode == "DEDICATED_NODE_CONFLICT" {
				if refusal == nil || refusal.Status != http.StatusConflict || len(refusal.Body) != 2 ||
					refusal.Body["error"] != tc.wantCode || refusal.Error() != "A dedicated node cannot have an enabled ordinary binding." ||
					errors.Is(refusal, pg) || isPortRefusal(refusal) || AWGPortListenerRefusal(raw) != nil {
					t.Fatal("ordinary write did not produce the dedicated node refusal")
				}
				var fromTyped *BulkError
				if err := bulkIndexError(7, refusal); !errors.As(err, &fromTyped) ||
					fromTyped.Status != http.StatusConflict || fromTyped.Code != tc.wantCode ||
					fromTyped.Index == nil || *fromTyped.Index != 7 {
					t.Fatal("bulk mapping lost the classified refusal or item index")
				}
			} else if refusal != nil {
				t.Fatal("unrelated write failure was classified as a dedicated node conflict")
			}
			err := bulkIndexError(7, raw)
			if tc.wantStatus == 0 {
				if err != raw {
					t.Fatal("retryable error was rewritten")
				}
				return
			}
			var indexed *BulkError
			if !errors.As(err, &indexed) || indexed.Status != tc.wantStatus || indexed.Code != tc.wantCode ||
				indexed.Index == nil || *indexed.Index != 7 || errors.Is(err, pg) || isPortRefusal(err) {
				t.Fatalf("bulk refusal did not preserve the expected status, code and item index, want %d %s index 7", tc.wantStatus, tc.wantCode)
			}
		})
	}
}
