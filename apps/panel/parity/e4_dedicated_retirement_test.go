package parity_test

import (
	"context"
	"crypto/x509"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/exitrights"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/membership"
	wire "github.com/icecompany-tech/iceslab/packages/contract"
)

// Keep the real queue isolated from other fixtures. Only the agent is simulated.
// Neither a refusal nor a retry still in flight may authorize a sale.
func TestE4DedicatedRetirementPostgres(t *testing.T) {
	withProductAccessOperator(t, func(f productAccessOperator) {
		f.login(t)
		checkDedicatedBindings(t, f, checkDedicatedWorker)
		checkDedicatedProcessChange(t, f)
	})
}

func checkDedicatedWorker(t *testing.T, f productAccessOperator, node, binding uuid.UUID, input exitrights.LeaseRequest) {
	t.Helper()
	ca, signer, caPEM, _ := jobCert(t, nil, nil, 41, 0)
	_, _, cert, key := jobCert(t, ca, signer, 42, x509.ExtKeyUsageServerAuth)
	_, _, client, clientKey := jobCert(t, ca, signer, 43, x509.ExtKeyUsageClientAuth)
	var pushes, unexpected atomic.Int32
	var generation atomic.Value
	refreshAgent := func() {
		t.Helper()
		seedDedicatedBindingInventory(t, f, node)
		var id uuid.UUID
		if err := f.pool.QueryRow(f.ctx, "SELECT generation FROM panel.node_address_inventory WHERE node_id=$1", node).Scan(&id); err != nil || id == uuid.Nil {
			t.Fatal("missing agent generation")
		}
		generation.Store(id.String())
	}
	accept := make(chan struct{})
	retry := make(chan struct{})
	ctx, stop := context.WithCancel(f.ctx)
	agent := jobAgent(t, ca, cert, key, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/entryRosterEpoch":
			_ = json.NewEncoder(w).Encode(map[string]any{"owned": false, "epoch": strings.Repeat("a", 64)})
		case "/applyInbounds":
			var req wire.ApplyInboundsRequest
			if r.Method != http.MethodPost || r.URL.RawQuery != "" || json.NewDecoder(r.Body).Decode(&req) != nil || req.Inbounds == nil || len(req.Inbounds) != 0 {
				unexpected.Add(1)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			switch pushes.Add(1) {
			case 1:
				w.WriteHeader(http.StatusServiceUnavailable)
				_, _ = io.WriteString(w, `{"error":"ADAPTER_FAILED"}`)
			case 2:
				close(retry)
				select {
				case <-accept:
					w.Header().Set("X-Iceslab-Retired", "v1")
					w.Header().Set("X-Iceslab-Retired-Generation", generation.Load().(string))
					_, _ = io.WriteString(w, `{"ok":true,"applied":0,"skipped":0}`)
				case <-ctx.Done():
				case <-r.Context().Done():
				}
			case 3:
				// A legacy peer can acknowledge a new revision without
				// proving daemon retirement.
				_, _ = io.WriteString(w, `{"ok":true,"applied":0,"skipped":0}`)
			case 4, 5:
				w.Header().Set("X-Iceslab-Retired", "v1")
				w.Header().Set("X-Iceslab-Retired-Generation", generation.Load().(string))
				_, _ = io.WriteString(w, `{"ok":true,"applied":0,"skipped":0}`)
			default:
				unexpected.Add(1)
				w.WriteHeader(http.StatusConflict)
			}
		default:
			unexpected.Add(1)
			w.WriteHeader(http.StatusNotFound)
		}
	})
	defer agent.Close()
	defer stop()
	f.exec("INSERT INTO keygen_ca(id,cert_pem,private_key_pem,panel_client_cert_pem,panel_client_key_pem) VALUES(1,$1,'fixture',$2,$3)", string(caPEM), string(client), string(clientKey))
	f.exec("UPDATE nodes SET address=$1 WHERE id=$2", agent.Listener.Addr().String(), node)
	// The inventory is scoped to the management endpoint. Re-observe it so
	// the failed reservation cannot be caused by the agent address change.
	refreshAgent()
	f.cleanup(func() {
		f.exec("DELETE FROM panel.inbound_retirements WHERE node_id=$1", node)
		f.exec("DELETE FROM keygen_ca WHERE id=1 AND cert_pem=$1", string(caPEM))
		f.exec("DELETE FROM panel.river_job WHERE args->>'nodeId'=$1 OR kind='membership_entry_roster_sweep'", node.String())
	})
	status, _ := f.request(t, true, http.MethodPut, "/api/bindings/"+binding.String(), map[string]any{"enabled": false}, f.origin)
	if status != http.StatusOK {
		t.Fatalf("dedicated disable status=%d", status)
	}
	var jobID, revision, prior int64
	if err := f.pool.QueryRow(ctx, `SELECT j.id, n.desired_revision, n.applied_revision
 FROM nodes n JOIN panel.river_job j ON j.args->>'nodeId'=n.id::text
 WHERE n.id=$1 AND j.kind='apply_node_inbounds' AND (j.args->>'requestedRevision')::bigint=n.desired_revision`, node).Scan(&jobID, &revision, &prior); err != nil || revision != prior+1 {
		t.Fatal("dedicated disable job missing")
	}
	done := make(chan error, 1)
	go func() { done <- membership.Run(ctx, f.pool, slog.New(slog.NewTextHandler(io.Discard, nil))) }()
	defer func() {
		stop()
		select {
		case err := <-done:
			if err != nil {
				t.Error("dedicated worker shutdown failed")
			}
		case <-time.After(16 * time.Second):
			t.Error("dedicated worker did not stop")
		}
	}()
	select {
	case <-retry:
	case <-time.After(20 * time.Second):
		t.Fatalf("dedicated worker retry missing, pushes=%d unexpected=%d", pushes.Load(), unexpected.Load())
	}
	check := func(confirmed bool) bool {
		t.Helper()
		var ok bool
		err := f.pool.QueryRow(ctx, `SELECT n.desired_revision=$3 AND j.attempt=2 AND
 CASE WHEN $5 THEN n.applied_revision=$3 AND n.last_inbound_sync_error IS NULL
 AND EXISTS (SELECT FROM panel.inbound_retirements r WHERE r.node_id=n.id AND r.revision=$3
     AND r.target=n.address AND r.built_at=n.last_inbound_sync_at)
 AND n.last_inbound_sync_at>=n.config_changed_at AND j.state='completed' AND j.metadata#>>'{output,state}'='acknowledged'
 ELSE NOT EXISTS (SELECT FROM panel.inbound_retirements r WHERE r.node_id=n.id)
 AND n.applied_revision=$4 AND n.last_inbound_sync_error->>'code'='adapter-failed'
 AND j.state='running' AND j.metadata#>>'{output,state}' IS DISTINCT FROM 'acknowledged' END
 FROM nodes n JOIN panel.river_job j ON j.id=$2 WHERE n.id=$1`, node, jobID, revision, prior, confirmed).Scan(&ok)
		return err == nil && ok
	}
	if !check(false) {
		t.Fatal("dedicated worker failed to retain rejected revision")
	}
	if _, err := exitrights.NewStore(f.pool).ReserveDedicated(ctx, input); !errors.Is(err, exitrights.ErrLeaseConflict) {
		t.Fatalf("dedicated reservation during unconfirmed retry: granted=%t staleInventory=%t", err == nil, errors.Is(err, exitrights.ErrUnconfirmed))
	}
	assertDedicatedInheritanceLeaseCount(t, f, input.OperationKey, 0)
	close(accept)
	for end := time.Now().Add(12 * time.Second); !check(true); {
		if time.Now().After(end) || ctx.Err() != nil {
			t.Fatal("dedicated retry was not acknowledged")
		}
		time.Sleep(50 * time.Millisecond)
	}
	if pushes.Load() != 2 || unexpected.Load() != 0 {
		t.Fatal("dedicated retirement made extra agent or roster calls")
	}

	// Explicitly resubmit the current address after the agent upgrade.
	// Even without an enabled binding this must request a fresh revision.
	refresh := func(want int64, receipt bool) {
		t.Helper()
		status, _ := f.request(t, true, http.MethodPut, "/api/nodes/"+node.String(), map[string]any{"address": agent.Listener.Addr().String()}, f.origin)
		if status != http.StatusOK {
			t.Fatalf("dedicated resync status=%d", status)
		}
		for end := time.Now().Add(12 * time.Second); ; {
			var ready bool
			err := f.pool.QueryRow(ctx, `SELECT n.desired_revision=$2 AND n.applied_revision=$2
 AND n.last_inbound_sync_error IS NULL
 AND (EXISTS (SELECT FROM panel.inbound_retirements r
 WHERE r.node_id=n.id AND r.revision=$2 AND r.target=n.address AND r.built_at=n.last_inbound_sync_at))=$3
 AND EXISTS (SELECT FROM panel.river_job j WHERE j.kind='apply_node_inbounds'
 AND j.args->>'nodeId'=n.id::text AND (j.args->>'requestedRevision')::bigint=$2
 AND j.state='completed' AND j.attempt=1 AND j.metadata#>>'{output,state}'='acknowledged')
 FROM nodes n WHERE n.id=$1`, node, want, receipt).Scan(&ready)
			if err != nil || ctx.Err() != nil || time.Now().After(end) {
				t.Fatalf("dedicated resync not confirmed, pushes=%d expectedReceipt=%t", pushes.Load(), receipt)
			}
			if ready {
				return
			}
			time.Sleep(50 * time.Millisecond)
		}
	}
	refresh(revision+1, false)
	if _, err := exitrights.NewStore(f.pool).ReserveDedicated(ctx, input); !errors.Is(err, exitrights.ErrLeaseConflict) {
		t.Fatal("earlier daemon receipt authorized a later legacy ACK")
	}
	assertDedicatedInheritanceLeaseCount(t, f, input.OperationKey, 0)
	refresh(revision+2, true)
	if pushes.Load() != 4 || unexpected.Load() != 0 {
		t.Fatal("dedicated resync did not issue exactly two new requests")
	}
	// A new agent can serve the same management address on the same
	// machine. A receipt from the old instance cannot authorize it.
	oldGeneration := generation.Load().(string)
	refreshAgent()
	if oldGeneration == generation.Load().(string) {
		t.Fatal("agent instance was not replaced")
	}
	if _, err := exitrights.NewStore(f.pool).ReserveDedicated(ctx, input); !errors.Is(err, exitrights.ErrLeaseConflict) {
		t.Fatal("dedicated old process receipt sold a replacement agent")
	}
	assertDedicatedInheritanceLeaseCount(t, f, input.OperationKey, 0)
	refresh(revision+3, true)
	if pushes.Load() != 5 || unexpected.Load() != 0 {
		t.Fatal("unexpected replacement agent requests")
	}
}
