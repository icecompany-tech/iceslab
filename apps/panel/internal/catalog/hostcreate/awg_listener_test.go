package hostcreate

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
)

func TestAWGPortListenerRefusal(t *testing.T) {
	for _, tc := range []struct {
		name, state, constraint, detail string
		want                            string
	}{
		{"port", "23505", "awg_port_listener_conflict", "443", "Port 443 conflicts"},
		{"upper_port", "23505", "awg_port_listener_conflict", "65535", "Port 65535 conflicts"},
		{"not_decimal", "23505", "awg_port_listener_conflict", "443 secret detail", "A port conflicts"},
		{"noncanonical", "23505", "awg_port_listener_conflict", "0443", "A port conflicts"},
		{"too_large", "23505", "awg_port_listener_conflict", "65536", "A port conflicts"},
		{"zero", "23505", "awg_port_listener_conflict", "0", "A port conflicts"},
		{"wrong_code", "23514", "awg_port_listener_conflict", "443", ""},
		{"wrong_constraint", "23505", "profile_node_bindings_node_id_port_transport_key", "443", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			source := &pgconn.PgError{
				Code: tc.state, ConstraintName: tc.constraint, Detail: tc.detail,
				Message: "secret detail", TableName: "secret detail", Where: "secret detail",
			}
			got := AWGPortListenerRefusal(fmt.Errorf("host write: %w", source))
			if tc.want == "" {
				if got != nil {
					t.Fatalf("unrelated error mapped to %v", got)
				}
				return
			}
			if got == nil || got.Status != 409 || len(got.Body) != 2 || got.Body["error"] != "PORT_IN_USE" ||
				!strings.HasPrefix(got.Error(), tc.want) || strings.Contains(got.Error(), "secret detail") ||
				errors.Is(got, source) {
				t.Fatalf("unexpected public refusal: %+v", got)
			}
			var indexed *BulkError
			if err := bulkIndexError(2, got); !isPortRefusal(got) || !errors.As(err, &indexed) ||
				indexed.Status != 409 || indexed.Code != "PORT_CONFLICT" || indexed.Index == nil || *indexed.Index != 2 {
				t.Fatalf("bulk conflict was not classified safely: %v", err)
			}
		})
	}
}
