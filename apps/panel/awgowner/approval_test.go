package awgowner

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
)

type approvalStub struct {
	version             atomic.Int64
	lookups, writes     atomic.Int64
	drop                bool
	conflict, malformed bool
	payload             chan []byte
}

func (s *approvalStub) RoundTrip(r *http.Request) (*http.Response, error) {
	raw, err := io.ReadAll(r.Body)
	_ = r.Body.Close()
	if err != nil {
		return nil, err
	}
	status := 200
	body := `{"revision":1}`
	if r.URL.Path == "/v1/awg/owner-version" {
		s.lookups.Add(1)
		body = fmt.Sprintf(`{"ownerVersion":%d}`, s.version.Load())
	} else {
		s.writes.Add(1)
		s.payload <- raw
		if s.conflict {
			status = 409
		}
		if s.malformed {
			body = "{}"
		}
		if s.drop {
			return nil, io.ErrUnexpectedEOF
		}
	}
	return &http.Response{StatusCode: status, Header: http.Header{"Cache-Control": {"no-store"}, "Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(body))}, nil
}

func approvalFixture(t *testing.T) (*Client, *approvalStub, Account, Device) {
	t.Helper()
	stub := &approvalStub{payload: make(chan []byte, 64)}
	stub.version.Store(3)
	c := &Client{cfg: Config{Address: "127.0.0.1:1", BindingID: uuid.New()}, http: &http.Client{Transport: stub}, pending: &approvals{buttons: map[string]*approval{}, devices: map[uuid.UUID]*approval{}}}
	t.Cleanup(c.Close)
	return c, stub, Account{OwnerID: uuid.New(), TelegramID: 9007199254740993}, Device{ID: uuid.New(), PublicKey: base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{7}, 32))}
}

func TestOneOwnerClick(t *testing.T) {
	c, stub, actor, d := approvalFixture(t)
	p, err := c.Prepare(t.Context(), actor, Reserve, d)
	if err != nil || len(p.CallbackData()) == 0 || len(p.CallbackData()) > 64 || stub.writes.Load() != 0 {
		t.Fatal("invalid read-only prompt")
	}
	if _, err = c.Prepare(t.Context(), actor, Reserve, d); !errors.Is(err, ErrBusy) {
		t.Fatal("duplicate prompt")
	}
	token := p.CallbackData()
	data, err := json.Marshal(p)
	if err != nil || bytes.Contains(data, []byte(token)) || strings.Contains(fmt.Sprintf("%+v %#v", p, p), token) {
		t.Fatal("logged approval token")
	}
	foreign := actor
	foreign.OwnerID = uuid.New()
	if err = c.Cancel(foreign, token); !errors.Is(err, ErrApproval) {
		t.Fatal("foreign cancellation")
	}
	if _, err = c.Confirm(t.Context(), foreign, token); !errors.Is(err, ErrApproval) {
		t.Fatal("foreign account")
	}
	p.Action = Revoke
	p.DeviceID = uuid.New()
	p.Generation = 3
	var group sync.WaitGroup
	var wins atomic.Int64
	for range 32 {
		group.Go(func() {
			result, err := c.Confirm(t.Context(), actor, token)
			if err == nil && result.Action == Reserve && result.DeviceID == d.ID && result.OperationID == p.OperationID && result.Revision == 1 {
				wins.Add(1)
			} else if !errors.Is(err, ErrApproval) {
				t.Error("unexpected confirmation outcome")
			}
		})
	}
	group.Wait()
	if wins.Load() != 1 || stub.lookups.Load() != 2 || stub.writes.Load() != 1 {
		t.Fatal("expected one write from one accepted click")
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(<-stub.payload, &fields) != nil || len(fields) != 9 || string(fields["telegramId"]) != "9007199254740993" || string(fields["ownerVersion"]) != "3" || string(fields["generation"]) != "1" || string(fields["bindingId"]) != "\""+c.cfg.BindingID.String()+"\"" || string(fields["deviceId"]) != "\""+d.ID.String()+"\"" {
		t.Fatal("selection or integer precision changed")
	}
}

func TestOwnerApprovalRefusals(t *testing.T) {
	for _, mode := range []string{"expiry", "cancel", "restart", "relink", "timeout", "write-conflict", "malformed"} {
		t.Run(mode, func(t *testing.T) {
			c, stub, actor, d := approvalFixture(t)
			p, err := c.Prepare(t.Context(), actor, Reserve, d)
			if err != nil {
				t.Fatal(err)
			}
			token := p.CallbackData()
			// Equal intentionally ignores the monotonic reading when one side lacks it.
			if reflect.DeepEqual(p.ExpiresAt, p.ExpiresAt.Round(0)) {
				t.Fatal("missing monotonic approval deadline")
			}
			want := ErrApproval
			var writes int64
			switch mode {
			case "expiry":
				c.pending.buttons[token].prompt.ExpiresAt = time.Now().Add(-time.Second)
			case "cancel":
				if err := c.Cancel(actor, token); err != nil {
					t.Fatal(err)
				}
			case "restart":
				c.Close()
			case "relink":
				stub.version.Store(5)
				want = ErrConflict
			case "write-conflict":
				stub.conflict = true
				want = ErrConflict
				writes = 1
			case "malformed":
				stub.malformed = true
				want = ErrResponse
				writes = 1
			case "timeout":
				stub.drop = true
				want = ErrUnavailable
				writes = 1
			}
			if _, err = c.Confirm(t.Context(), actor, token); !errors.Is(err, want) || errors.Is(err, ErrOutcomeUnknown) != (writes == 1) {
				t.Fatalf("confirmation returned %v", err)
			}
			if _, err = c.Confirm(t.Context(), actor, token); !errors.Is(err, ErrApproval) || stub.writes.Load() != writes {
				t.Fatal("stale callback produced another write")
			}
		})
	}
}
func TestOwnerInvalidDeviceBeforeLookup(t *testing.T) {
	c, stub, actor, d := approvalFixture(t)
	for _, action := range []Action{Issue, Revoke, "other"} {
		if _, err := c.Prepare(t.Context(), actor, action, d); !errors.Is(err, ErrInvalid) {
			t.Fatal("invalid action or revision")
		}
	}
	for _, bad := range []Device{{ID: d.ID, PublicKey: d.PublicKey, Revision: 1}, {PublicKey: d.PublicKey}, {ID: d.ID, PublicKey: base64.StdEncoding.EncodeToString(make([]byte, 32))}, {ID: d.ID, PublicKey: d.PublicKey, PSKSHA256: "0"}} {
		if _, err := c.Prepare(t.Context(), actor, Reserve, bad); !errors.Is(err, ErrInvalid) {
			t.Fatal("invalid device")
		}
	}
	if stub.lookups.Load() != 0 || stub.writes.Load() != 0 {
		t.Fatal("invalid request reached transport")
	}
}
