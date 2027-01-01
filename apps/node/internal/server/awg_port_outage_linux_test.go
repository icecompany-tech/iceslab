package server

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"os"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/node/internal/awgports"
	"github.com/icecompany-tech/iceslab/apps/node/internal/nativegre"
)

// The control listener must still confirm this exact, unexpired grant.
// Its answer is never substituted for the stopped service's response.
type portLookupOutage struct {
	prepared atomic.Pointer[awgports.InstallCommand]
	refused  atomic.Bool
	verified atomic.Int32
	intent   string // protected by the kernel lab request mutex
}

func (o *portLookupOutage) expected(ctx context.Context, key awgports.ReservationRef, got, want nativegre.AWGPortGrant, err, other error) bool {
	q := o.prepared.Load()
	if os.Getenv("ICESLAB_E4_PORT_SESSION_LOSS") == "1" {
		return q != nil && key.ID == q.Reservation && key.Version == q.Version &&
			err == nativegre.ErrPortLookupDenied && other == err && got == (nativegre.AWGPortGrant{}) && want == got &&
			ctx.Err() == nil && q.Until > time.Now().Unix()+1 && o.refused.CompareAndSwap(false, true)
	}
	return q != nil && key.ID == q.Reservation && key.Version == q.Version && err == nativegre.ErrNativeGREUnready && ctx.Err() == nil && got == (nativegre.AWGPortGrant{}) &&
		other == nil && want.MatchesInstall(*q) && q.Until > time.Now().Unix()+1 && o.refused.CompareAndSwap(false, true)
}

func (o *portLookupOutage) check(t *testing.T, q awgports.InstallCommand, path string, rec *httptest.ResponseRecorder, gen uuid.UUID, arm bool) {
	t.Helper()
	transport := "tcp"
	if os.Getenv("ICESLAB_E4_PORT_LIVE_UDP") == "1" {
		transport = "udp"
	}
	if q.Generation != gen || q.Transport != transport || q.First != 24011 || q.Last != 24012 || q.Nonce == uuid.Nil {
		t.Error("wrong outage identity")
	}
	if !arm {
		var reply portInstallReply
		if path != portPreparePath || rec.Code != 200 || !q.Valid(false) || json.Unmarshal(rec.Body.Bytes(), &reply) != nil || !reply.OK || len(reply.Intent) != 64 || !o.prepared.CompareAndSwap(nil, &q) {
			t.Error("missing outage preparation")
		}
		o.intent = reply.Intent
		return
	}
	p := o.prepared.Load()
	var ack portInstallReply
	ok := rec.Code == 409 && rec.Body.Len() == 0 && o.refused.Load()
	if phase := os.Getenv("ICESLAB_E4_PORT_SESSION_AFTER"); phase == "4" || phase == "5" || phase == "6" {
		ok = rec.Code == 200 && json.Unmarshal(rec.Body.Bytes(), &ack) == nil && ack.OK && ack.Intent == o.intent && !o.refused.Load()
	}
	if p == nil || path != portArmPath || !ok || q.Intent != o.intent || q.Nonce == p.Nonce {
		t.Error("unconfirmed outage rejection")
		return
	}
	q.Nonce, q.Intent, q.ArmBeforeMS = p.Nonce, "", 0
	if q != *p {
		t.Error("outage ARM changed identity")
	}
}
