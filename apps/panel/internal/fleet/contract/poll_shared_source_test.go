package contract

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

func TestPollHealthPersistsSharedSourceOnlyWithPersonalSource(t *testing.T) {
	for _, tc := range []struct {
		name, body                     string
		personal, shared, storedShared bool
	}{
		{"both", `{"status":"ok","cores":[],"personalSourceV1":true,"sharedSourceV1":true}`, true, true, true},
		{"personal only", `{"status":"ok","cores":[],"personalSourceV1":true}`, true, false, false},
		{"shared alone", `{"status":"ok","cores":[],"sharedSourceV1":true}`, false, true, false},
		{"personal false", `{"status":"ok","cores":[],"personalSourceV1":false,"sharedSourceV1":true}`, false, true, false},
		{"shared false", `{"status":"ok","cores":[],"personalSourceV1":true,"sharedSourceV1":false}`, true, false, false},
		{"legacy report clears both", `{"status":"ok","cores":[]}`, false, false, false},
		{"nested capability is ignored", `{"status":"ok","cores":[{"name":"xray","running":true,"sharedSourceV1":true}],"personalSourceV1":true}`, true, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pki := newTransportTestPKI(t)
			addr := pki.serve(t, func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/healthz" {
					t.Errorf("unexpected path %q", r.URL.Path)
					w.WriteHeader(http.StatusNotFound)
					return
				}
				_, _ = io.WriteString(w, tc.body)
			})
			transport, db := pki.transport(t, addr)
			health, err := transport.PollHealth(t.Context(), db.id)
			if err != nil {
				t.Fatal(err)
			}
			if health.PersonalSourceV1 != tc.personal || health.SharedSourceV1 != tc.shared {
				t.Fatalf("decoded capabilities personal=%t shared=%t", health.PersonalSourceV1, health.SharedSourceV1)
			}

			now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
			node := PollNode{ID: db.id, Address: addr, version: "fixture", oldCores: []byte(
				`{"observedAt":"2025-12-31T23:59:59.000Z","cores":[],"personalSourceV1":true,"sharedSourceV1":true}`,
			)}
			// A matched snapshot correctly sends no update. Use an empty
			// previous inventory for the positive observation.
			if tc.storedShared {
				node.oldCores = nil
			}
			tx := &pollCapabilityTx{t: t}
			changed, err := RecordPollHealth(t.Context(), tx, node, &health, nil, now)
			if err != nil || !changed {
				t.Fatalf("record health: changed=%t err=%v", changed, err)
			}
			var inventory map[string]json.RawMessage
			if err := json.Unmarshal(tx.inventory, &inventory); err != nil {
				t.Fatalf("decode nodes.cores update: %v", err)
			}
			requireStored := func(key string, want bool) {
				t.Helper()
				value, present := inventory[key]
				if present != want || (present && string(value) != "true") {
					t.Fatalf("nodes.cores %s = %s, want explicit true=%t", key, value, want)
				}
			}
			requireStored("personalSourceV1", tc.personal)
			requireStored("sharedSourceV1", tc.storedShared)
		})
	}
}

type pollCapabilityTx struct {
	pgx.Tx
	t         *testing.T
	inventory []byte
}

func (tx *pollCapabilityTx) Exec(_ context.Context, query string, arguments ...any) (pgconn.CommandTag, error) {
	tx.t.Helper()
	if !strings.HasPrefix(query, "-- name: ApplyHealthPoll ") || !strings.Contains(query, "cores=COALESCE($6::jsonb,n.cores)") || len(arguments) < 6 {
		tx.t.Fatalf("unexpected health persistence call")
	}
	inventory, ok := arguments[5].([]byte)
	if !ok {
		tx.t.Fatalf("unexpected nodes.cores argument type %T", arguments[5])
	}
	tx.inventory = inventory
	return pgconn.NewCommandTag("UPDATE 1"), nil
}
