package awgowner

import (
	"encoding/json"
	"errors"
	"net/netip"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/awgprofile"
)

func TestRouterPortApproval(t *testing.T) {
	c, stub, actor, d := approvalFixture(t)
	d.Revision = 2
	ctx := t.Context()
	if _, err := c.Prepare(ctx, actor, RouterPorts, d); !errors.Is(err, ErrInvalid) {
		t.Fatal("unbound approval")
	}
	if _, err := c.PrepareRouterPorts(ctx, actor, d, 0); !errors.Is(err, ErrInvalid) || stub.lookups.Load() != 0 {
		t.Fatal("invalid delivery")
	}
	prompt, err := c.PrepareRouterPorts(ctx, actor, d, 7)
	if err != nil {
		t.Fatal(err)
	}
	stub.drop = true
	prompt.DeliveryRevision = 8
	if _, err = c.Confirm(ctx, actor, prompt.CallbackData()); !errors.Is(err, ErrOutcomeUnknown) {
		t.Fatal("ambiguous result")
	}
	if _, err = c.Confirm(ctx, actor, prompt.CallbackData()); !errors.Is(err, ErrApproval) || stub.writes.Load() != 1 {
		t.Fatal("repeated request")
	}
	var sent struct{ DeliveryRevision, ExpectedRevision int64 }
	if json.Unmarshal(<-stub.payload, &sent) != nil || sent.DeliveryRevision != 7 || sent.ExpectedRevision != 2 {
		t.Fatal("mutable approval")
	}
	prompt.DeliveryRevision = 7
	a := &approval{prompt: prompt, device: d, operation: prompt.OperationID}
	p := awgprofile.PortReply{OperationID: a.operation, DeviceID: d.ID, BindingID: c.cfg.BindingID, Generation: 1, Revision: 2, DeliveryRevision: 7, ExternalIP: netip.MustParseAddr("1.1.1.1"), TrustedLANOnly: true, ValidUntil: time.Now().Unix() + 20, Ranges: []PortRange{{Transport: "tcp", First: 24011, Last: 24012, PeerFirst: 31011}, {Transport: "udp", First: 24011, Last: 24012, PeerFirst: 31011}}}
	raw, _ := json.Marshal(p)
	result, err := c.result(a, raw)
	if err != nil {
		t.Fatal(err)
	}
	stale := *a
	stale.prompt.ExpiresAt = time.Now()
	if got, err := c.result(&stale, raw); !errors.Is(err, ErrResponse) || got != (Result{}) {
		t.Fatal("approval expired in transit")
	}
	copied := result
	out, err := result.MiniUPnP()
	if err != nil || len(out.Ranges) != 2 || out.Ranges[1] != p.Ranges[1] || !out.TrustedLANOnly {
		t.Fatal("range")
	}
	if encoded, _ := json.Marshal(out); string(encoded) != "{}" {
		t.Fatal("private export serialized")
	}
	if _, err := copied.MiniUPnP(); !errors.Is(err, ErrApproval) {
		t.Fatal("duplicate export")
	}
	refuse := func(b []byte) {
		t.Helper()
		if got, err := c.result(a, b); !errors.Is(err, ErrResponse) || got != (Result{}) {
			t.Fatal("untrusted response")
		}
	}
	for _, suffix := range []string{",\"extra\":1}", ",\"revision\":2}", "}{}"} {
		refuse([]byte(string(raw[:len(raw)-1]) + suffix))
	}
	type reply = awgprofile.PortReply
	for _, bad := range []func(*reply){
		func(r *reply) { r.OperationID = uuid.New() }, func(r *reply) { r.DeviceID = uuid.New() }, func(r *reply) { r.BindingID = uuid.New() }, func(r *reply) { r.Generation = 3 },
		func(r *reply) { r.DeliveryRevision++ }, func(r *reply) { r.Revision++ }, func(r *reply) { r.TrustedLANOnly = false },
		func(r *reply) { r.ExternalIP = netip.MustParseAddr("10.0.0.1") }, func(r *reply) { r.ValidUntil = time.Now().Unix() }, func(r *reply) { r.ValidUntil += 60 },
		func(r *reply) { r.Ranges = nil }, func(r *reply) { r.Ranges[1].Transport = "tcp" }, func(r *reply) { r.Ranges[1].PeerFirst = 65535 },
	} {
		q := p
		q.Ranges = append([]PortRange(nil), p.Ranges...)
		bad(&q)
		encoded, _ := json.Marshal(q)
		refuse(encoded)
	}
}
