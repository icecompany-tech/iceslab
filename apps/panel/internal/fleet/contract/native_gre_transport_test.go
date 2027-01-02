package contract

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/netip"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	wire "github.com/icecompany-tech/iceslab/packages/contract"
)

func TestNativeGRETransportMTLS(t *testing.T) {
	pki := newTransportTestPKI(t)
	var calls atomic.Int32
	var malformed, wrongAttempt atomic.Bool
	type reply struct {
		status    int
		body      string
		truncated bool
	}
	var refusal atomic.Pointer[reply]
	addr := pki.serve(t, func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.TLS == nil || len(r.TLS.VerifiedChains) == 0 || r.Method != http.MethodPost || r.URL.RawQuery != "" {
			t.Error("missing authenticated POST")
			w.WriteHeader(403)
			return
		}
		var f wire.NativeGREFence
		dec := json.NewDecoder(r.Body)
		dec.DisallowUnknownFields()
		var err error
		switch r.URL.Path {
		case wire.NativeGREPreparePath:
			var p wire.NativeGREPrepareRequest
			err = dec.Decode(&p)
			f = p.Fence
		case wire.NativeGRECommitPath:
			var c wire.NativeGRECommitRequest
			err = dec.Decode(&c)
			f = c.Fence
		case wire.NativeGRERevokePath, wire.NativeGREProbePath:
			err = dec.Decode(&f)
		default:
			t.Error("unexpected endpoint")
			w.WriteHeader(404)
			return
		}
		if err != nil {
			t.Error(err)
			w.WriteHeader(400)
			return
		}
		if resp := refusal.Load(); resp != nil {
			if resp.truncated {
				w.Header().Set("Content-Length", "4096")
			}
			w.WriteHeader(resp.status)
			_, _ = w.Write([]byte(resp.body))
			return
		}
		var result any = f
		if r.URL.Path == wire.NativeGREProbePath {
			result = wire.NativeGREACK{NodeID: f.NodeID, Generation: f.Generation, Revision: f.Revision, PlanSHA256: f.PlanSHA256, ObservedAt: time.Now().UTC(), OuterMTU: 1500, KernelGRE: true, PeerRoute: true, Protocol47: true, ReturnPath: true, PMTUAndMSS: true, Egress: []wire.NativeGREEgressACK{{Source: netip.MustParsePrefix("10.0.0.3/32"), SNAT: netip.MustParseAddr("192.0.2.3"), TCP: true, UDP: true, ICMP: true}}}
		} else if wrongAttempt.Load() {
			f.AttemptID = uuid.New()
			result = f
		} else if malformed.Load() {
			f.Generation = uuid.New()
			result = f
		}
		b, err := json.Marshal(result)
		if err != nil {
			t.Error(err)
			return
		}
		if r.URL.Path == wire.NativeGREProbePath && malformed.Load() {
			b = []byte(strings.Replace(string(b), `"udp":true`, `"udp":false,"udp":true`, 1))
		}
		if _, err := w.Write(b); err != nil {
			t.Error(err)
		}
	})
	agents, db := pki.transport(t, addr)
	client := NativeGRETransport{Agents: agents}
	now := time.Now().UTC()
	p := wire.NativeGREPlan{PairID: uuid.New(), LinkID: uuid.New(), AttemptID: uuid.New(), Revision: "1", IssuedAt: now, ValidUntil: now.Add(time.Minute)}
	p.Entry.NodeID, p.Entry.Generation = db.id, uuid.New()
	p.Exit.NodeID, p.Exit.Generation = uuid.New(), uuid.New()
	sum, err := p.Digest()
	if err != nil {
		t.Fatal(err)
	}
	f := wire.NativeGREFence{Side: wire.NativeGREEntry, NodeID: db.id, Generation: p.Entry.Generation, Revision: p.Revision, ValidUntil: p.ValidUntil, AttemptID: p.AttemptID, LinkID: p.LinkID, PlanSHA256: sum}
	ctx := t.Context()
	if got, err := client.Prepare(ctx, wire.NativeGREPrepareRequest{Plan: p, Fence: f}); err != nil || got != f {
		t.Fatalf("prepare: %v", err)
	}
	ack, err := client.Probe(ctx, f)
	if err != nil || len(ack.Egress) != 1 || !ack.Egress[0].UDP {
		t.Fatalf("probe: %v", err)
	}
	exit := f
	exit.Side, exit.NodeID, exit.Generation = wire.NativeGREExit, p.Exit.NodeID, p.Exit.Generation
	peer := ack
	peer.NodeID, peer.Generation = exit.NodeID, exit.Generation
	cmd := wire.NativeGRECommitRequest{Fence: f, EntryProbe: ack, ExitProbe: peer}
	if _, err := client.Commit(ctx, cmd); !errors.Is(err, ErrAgentUnconfirmed) {
		t.Fatal("entry without exit")
	}
	cmd.ExitCommitted = &exit
	if got, err := client.Commit(ctx, cmd); err != nil || got != f {
		t.Fatalf("commit: %v", err)
	}
	stale := f
	stale.ValidUntil = now.Add(-time.Minute)
	if _, err := client.Probe(ctx, stale); !errors.Is(err, ErrAgentUnconfirmed) {
		t.Fatal("late probe")
	}
	if got, err := client.Revoke(ctx, stale); err != nil || got != stale {
		t.Fatalf("late revoke: %v", err)
	}
	prepare := wire.NativeGREPrepareRequest{Plan: p, Fence: f}
	p.Key++
	if _, err := client.Prepare(ctx, wire.NativeGREPrepareRequest{Plan: p, Fence: f}); !errors.Is(err, ErrAgentUnconfirmed) {
		t.Fatal("tampered plan")
	}
	wrongAttempt.Store(true)
	if got, err := client.Revoke(ctx, f); got != (wire.NativeGREFence{}) || !errors.Is(err, ErrNativeGREAttemptMismatch) || !errors.Is(err, ErrAgentUnconfirmed) {
		t.Fatal("foreign attempt was not distinguished from a lost response")
	}
	wrongAttempt.Store(false)
	malformed.Store(true)
	if _, err := client.Revoke(ctx, f); !errors.Is(err, ErrAgentUnconfirmed) || errors.Is(err, ErrNativeGREAttemptMismatch) {
		t.Fatal("foreign generation")
	}
	if _, err := client.Probe(ctx, f); !errors.Is(err, ErrAgentUnconfirmed) {
		t.Fatal("duplicate egress field")
	}
	if n := calls.Load(); n != 7 {
		t.Fatalf("unexpected requests: %d", n)
	}

	malformed.Store(false)
	const conflict = `{"error":"NATIVE_GRE_CONFLICT","message":"private diagnostic"}`
	for _, tc := range []struct {
		resp reply
		want bool
	}{
		{reply{409, conflict, false}, true},
		{reply{409, conflict, true}, false},
		{reply{503, conflict, false}, false},
		{reply{200, conflict, false}, false},
		{reply{409, conflict + "{}", false}, false},
		{reply{409, strings.Replace(conflict, "CONFLICT", "UNREADY", 1), false}, false},
		{reply{409, `{"error":"NATIVE_GRE_CONFLICT"}`, false}, false},
		{reply{409, `{"extra":true,` + conflict[1:], false}, false},
		{reply{409, `{"message":"duplicate",` + conflict[1:], false}, false},
	} {
		refusal.Store(&tc.resp)
		before := calls.Load()
		got, err := client.Prepare(ctx, prepare)
		if got != (wire.NativeGREFence{}) || !errors.Is(err, ErrAgentUnconfirmed) || errors.Is(err, ErrNativeGREPrepareConflict) != tc.want || strings.Contains(err.Error(), "private diagnostic") || calls.Load() != before+1 {
			t.Fatalf("unexpected Prepare refusal classification for HTTP %d (truncated %t, want conflict %t)", tc.resp.status, tc.resp.truncated, tc.want)
		}
	}
	refusal.Store(&reply{409, conflict, false})
	before := calls.Load()
	if got, err := client.Revoke(ctx, f); got != (wire.NativeGREFence{}) || !errors.Is(err, ErrAgentUnconfirmed) || errors.Is(err, ErrNativeGREPrepareConflict) || calls.Load() != before+1 {
		t.Fatal("Revoke misclassified as Prepare")
	}
}
