package contract

import (
	"errors"
	"net/http"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	wire "github.com/icecompany-tech/iceslab/packages/contract"
)

func nativeGREInventoryJSON(node, generation uuid.UUID, observed time.Time) string {
	return `{"schema":1,"nodeId":"` + node.String() + `","generation":"` + generation.String() +
		`","revision":"1","observedAt":"` + observed.UTC().Format(time.RFC3339Nano) +
		`","nativeGREv1":true,"resources":{"nodeId":"` + node.String() +
		`","tunnels":[],"routes":[],"addresses":[],"snat":[],"assignedSnat":[],"tables":[],"priorities":[]}}`
}

func TestNativeGREInventoryTransportMTLS(t *testing.T) {
	pki := newTransportTestPKI(t)
	nodeID := uuid.New()
	generation := uuid.New()
	var status atomic.Int32
	var body atomic.Value
	status.Store(http.StatusOK)
	body.Store(nativeGREInventoryJSON(nodeID, generation, time.Now().UTC()))
	var calls atomic.Int32
	address := pki.serve(t, func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.TLS == nil || len(r.TLS.VerifiedChains) == 0 || r.Method != http.MethodGet || r.URL.Path != wire.NativeGREInventoryPath || r.URL.RawQuery != "" {
			t.Error("inventory request lost registered mTLS GET route")
		}
		w.WriteHeader(int(status.Load()))
		_, _ = w.Write([]byte(body.Load().(string)))
	})
	transport, db := pki.transport(t, address)
	db.id = nodeID
	client := NativeGRETransport{Agents: transport}

	got, err := client.ReadInventory(t.Context(), nodeID)
	if err != nil || got.NodeID != nodeID || got.Generation != generation || got.Revision != "1" || !got.NativeGREv1 {
		t.Fatalf("valid inventory was not accepted: err=%v", err)
	}

	for _, tc := range []struct {
		name   string
		status int
		body   string
		want   error
	}{
		{name: "unsupported", status: http.StatusNotFound, body: "", want: ErrAgentUnsupported},
		{name: "malformed", status: http.StatusOK, body: `{`, want: ErrAgentUnconfirmed},
		{name: "redirect", status: http.StatusTemporaryRedirect, body: "", want: ErrAgentUnconfirmed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			status.Store(int32(tc.status))
			body.Store(tc.body)
			before := calls.Load()
			got, err := client.ReadInventory(t.Context(), nodeID)
			if !errors.Is(err, tc.want) || !reflect.DeepEqual(got, wire.NativeGREInventory{}) {
				t.Fatalf("err=%v, want %v and no partial value", err, tc.want)
			}
			if calls.Load() != before+1 {
				t.Fatal("inventory request was retried or redirected")
			}
		})
	}
}

func TestNativeGREInventoryTransportRejectsOversizedBody(t *testing.T) {
	pki := newTransportTestPKI(t)
	nodeID := uuid.New()
	address := pki.serve(t, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(strings.Repeat("x", wire.NativeGREInventoryMaxBytes+1)))
	})
	transport, db := pki.transport(t, address)
	db.id = nodeID
	got, err := (NativeGRETransport{Agents: transport}).ReadInventory(t.Context(), nodeID)
	if !errors.Is(err, ErrAgentUnconfirmed) || !reflect.DeepEqual(got, wire.NativeGREInventory{}) {
		t.Fatalf("err=%v, want bounded rejection", err)
	}
}
