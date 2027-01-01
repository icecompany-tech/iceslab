package awgowner

import (
	"errors"
	"net/http"
	"testing"
	"time"
)

type clockStepTransport struct {
	stub   *approvalStub
	onRead bool
	step   func()
}

func (r clockStepTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := r.stub.RoundTrip(req)
	if (req.URL.Path == "/v1/awg/owner-version") == r.onRead {
		r.step()
	}
	return resp, err
}

func TestOwnerApprovalClock(t *testing.T) {
	// Unix-second boundaries must agree with OwnerIssue.fresh even when
	// ExpiresAt itself has a fractional part.
	end := time.Unix(1900000000, 0)
	p := Prompt{ExpiresAt: end.Add(900 * time.Millisecond)}
	start := end.Add(-time.Minute)
	if p.validAt(start.Add(-time.Nanosecond)) || !p.validAt(start) ||
		!p.validAt(end.Add(-time.Nanosecond)) || p.validAt(end) {
		t.Fatal("wrong assertion window")
	}
	for _, when := range []string{"before click", "during version check", "during write"} {
		c, stub, actor, d := approvalFixture(t)
		p, err := c.Prepare(t.Context(), actor, Reserve, d)
		if err != nil {
			t.Fatal(err)
		}
		token := p.CallbackData()
		a := c.pending.buttons[token]
		// Emulate a wire assertion dated in the future without changing the
		// host clock. The stub and the client run synchronously in this test.
		shift := func() { a.prompt.ExpiresAt = time.Now().Add(2 * time.Minute) }
		if when == "before click" {
			shift()
		} else {
			c.http.Transport = clockStepTransport{stub, when == "during version check", shift}
		}
		got, err := c.Confirm(t.Context(), actor, token)
		writes, reads := int64(0), int64(2)
		want := ErrApproval
		if when == "before click" {
			reads = 1
		}
		if when == "during write" {
			writes = 1
			want = ErrResponse
		}
		if got != (Result{}) || !errors.Is(err, want) || errors.Is(err, ErrOutcomeUnknown) != (writes != 0) ||
			stub.lookups.Load() != reads || stub.writes.Load() != writes {
			t.Errorf("future assertion accepted or incorrectly classified %s", when)
		}
		beforeReads, beforeWrites := stub.lookups.Load(), stub.writes.Load()
		if _, err = c.Confirm(t.Context(), actor, token); !errors.Is(err, ErrApproval) ||
			stub.lookups.Load() != beforeReads || stub.writes.Load() != beforeWrites {
			t.Fatal("button reused")
		}
		if _, err = c.Prepare(t.Context(), actor, Reserve, d); err != nil {
			t.Fatal("device remained locked")
		}
	}
}
