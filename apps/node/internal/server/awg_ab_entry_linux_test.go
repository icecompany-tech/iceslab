//go:build linux

package server

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/node/internal/dto"
	ng "github.com/icecompany-tech/iceslab/apps/node/internal/nativegre"
)

// Only the isolated AB fixture installs this handler. Keep the existing
// mTLS listener, panel pin, request decoder, Control and Executor. Suppress
// the first successful revoke receipt after the real entry gate closes.
type abEntryHTTP struct {
	mu         sync.Mutex
	routes     *http.ServeMux
	calls      []int
	gate       *ng.LinuxNFTFence
	expected   ng.FencePlan
	root       string
	recovered  bool
	expired    bool
	partial    bool
	extraCalls int
	addresses  http.HandlerFunc
}

func (s *abEntryHTTP) handler(other http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		code := 0
		switch r.URL.Path {
		case dto.AddressInventoryPath:
			s.mu.Lock()
			addresses := s.addresses
			s.mu.Unlock()
			if addresses != nil {
				addresses(w, r)
			} else {
				other.ServeHTTP(w, r)
			}
			return
		case ng.NativeGREPreparePath:
			code = 1
		case ng.NativeGREProbePath:
			code = 2
		case ng.NativeGRECommitPath:
			code = 3
		case ng.NativeGRERevokePath:
			code = 4
		case ng.NativeGREInventoryPath:
			code = 5
		default:
			other.ServeHTTP(w, r)
			return
		}
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.routes == nil {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		// Only the two current-owner withdrawals close an open permit.
		// The retry and late revoke have no right to close another one.
		exit := s.expected.Side == ng.ExitSide
		final := 11
		if exit {
			final = 9
		}
		if s.recovered && !s.expired {
			final += 2 // rejected prepare followed by inventory GET
		}
		final += s.extraCalls
		rollback := code == 4 && s.partial
		if rollback {
			// Entry was only prepared. The scheduler must close it first.
			err := s.gate.CheckOpen(r.Context(), s.expected)
			if exit {
				path := filepath.Join(s.root, "ab-closed-2")
				digest, readErr := os.ReadFile(path)
				if err != nil || readErr != nil || string(digest) != hex.EncodeToString(s.expected.Owner.Digest[:]) {
					w.WriteHeader(http.StatusConflict)
					return
				}
			} else if err != ng.ErrNativeGREUnready {
				w.WriteHeader(http.StatusConflict)
				return
			}
		}
		current := !s.partial && code == 4 && (len(s.calls) == 3 || len(s.calls) == final)
		if current && s.recovered && s.gate.CheckOpen(r.Context(), s.expected) != ng.ErrNativeGREUnready {
			w.WriteHeader(http.StatusConflict)
			return
		}
		if current && !s.recovered && s.gate.CheckOpen(r.Context(), s.expected) != nil {
			w.WriteHeader(http.StatusConflict)
			return
		}
		first := current && len(s.calls) == 3
		if first && !s.probeSurvivor(r.Context(), exit, true) {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		out := httptest.NewRecorder()
		s.routes.ServeHTTP(out, r)
		if out.Code != http.StatusOK {
			var failure struct{ Error string }
			if code == 1 && out.Code == http.StatusConflict && json.Unmarshal(out.Body.Bytes(), &failure) == nil && failure.Error == "NATIVE_GRE_CONFLICT" {
				code = -1
			} else {
				code = -100 - code
			}
		}
		if (current || rollback) && code == 4 && !s.recordClosed(r.Context(), out.Body.Bytes()) {
			code = -code
			out.Code = http.StatusInternalServerError
		}
		if current && (first || s.recovered) && code == 4 && !s.probeSurvivor(r.Context(), exit, false) {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		// On the first registered retry, corrupt just the attempt identity
		// of a real, successful receipt. A 200 alone must not allow resume.
		if !exit && code == 4 && len(s.calls) == 5 {
			var ack ng.NativeGREFence
			if !s.closedReceipt(r.Context(), out.Body.Bytes(), &ack) {
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			ack.AttemptID = uuid.New()
			s.calls = append(s.calls, -4)
			writeJSON(w, http.StatusOK, ack)
			return
		}
		s.calls = append(s.calls, code)
		if !exit && code == 4 && len(s.calls) == 4 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		for k, v := range out.Header() {
			w.Header()[k] = v
		}
		w.WriteHeader(out.Code)
		_, _ = w.Write(out.Body.Bytes())
	})
}

func abRecoveryWindow(deadline time.Time, expired bool) bool {
	if expired {
		return !time.Now().Before(deadline)
	}
	return time.Now().Before(deadline.Truncate(time.Second))
}

// Bracket the first real permit removal and hold each post-crash receipt.
// The independent client must return the challenge through its existing and
// new UDP mappings and complete both TCP round trips within this request.
func (s *abEntryHTTP) probeSurvivor(ctx context.Context, exit, open bool) bool {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	var dialer net.Dialer
	socket := "ab-before.sock"
	if s.recovered {
		socket = "ab-crash.sock"
	}
	c, err := dialer.DialContext(ctx, "unixpacket", filepath.Join(s.root, socket))
	if err != nil {
		return false
	}
	defer c.Close()
	deadline, _ := ctx.Deadline()
	if c.SetDeadline(deadline) != nil {
		return false
	}
	side, state := "entry", "closed"
	if exit {
		side = "exit"
	}
	if open {
		state = "open"
	} else if s.recovered {
		state = "recovered"
	}
	var nonce [32]byte
	rand.Read(nonce[:])
	challenge := append([]byte(side+"/"+state+":"), nonce[:]...)
	if n, err := c.Write(challenge); err != nil || n != len(challenge) {
		return false
	}
	var echo [64]byte
	n, err := c.Read(echo[:])
	if err != nil || n != len(challenge) || !bytes.Equal(echo[:n], challenge) {
		return false
	}
	stateErr := s.gate.CheckOpen(ctx, s.expected)
	return ctx.Err() == nil && abRecoveryWindow(s.expected.ValidUntil, s.expired) &&
		((open && stateErr == nil) || (!open && stateErr == ng.ErrNativeGREUnready))
}

// This private witness is checked synchronously before calling the exit,
// before the coordinator can record its response. It is never used as
// an agent receipt or to authorize a new route.
func (s *abEntryHTTP) closedReceipt(ctx context.Context, body []byte, ack *ng.NativeGREFence) bool {
	p := s.expected
	side := ng.NativeGREEntry
	if p.Side == ng.ExitSide {
		side = ng.NativeGREExit
	}
	if json.Unmarshal(body, ack) != nil || ack.Side != side || ack.LinkID != p.Owner.LinkID ||
		ack.AttemptID != p.Owner.AttemptID || ack.NodeID != p.Owner.NodeID || ack.Generation != p.Owner.Generation ||
		ack.PlanSHA256 != hex.EncodeToString(p.Owner.Digest[:]) || ack.Revision != strconv.FormatUint(p.Owner.Revision, 10) ||
		!ack.ValidUntil.Equal(p.ValidUntil) || s.gate.CheckOpen(ctx, p) != ng.ErrNativeGREUnready ||
		!abRecoveryWindow(p.ValidUntil, s.expired) {
		return false
	}
	return true
}

func (s *abEntryHTTP) recordClosed(ctx context.Context, body []byte) bool {
	var ack ng.NativeGREFence
	if !s.closedReceipt(ctx, body, &ack) {
		return false
	}
	prefix := "ab-closed-"
	if ack.Side == ng.NativeGREExit {
		prefix = "ab-exit-closed-"
	}
	f, err := os.OpenFile(filepath.Join(s.root, prefix+ack.Revision), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return false
	}
	_, err = f.WriteString(ack.PlanSHA256)
	return f.Close() == nil && err == nil
}

func (s *abEntryHTTP) check(t *testing.T, want ...int) {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	if !reflect.DeepEqual(s.calls, want) {
		t.Fatalf("entry calls %v", s.calls)
	}
}

// Route operations and GRE probe results are synthetic. The observer's
// veth remains up even after RemoveOwned to expose any residual permit.
type abEntryLab struct {
	mu       sync.Mutex
	dir      string
	id       ng.JournalIdentity
	view     ng.Observation
	expected ng.Admission
	route    *ng.NetlinkPlan
}

// Independently read the v1 snapshot at a quiescent point. A closed
// kernel gate alone cannot distinguish recovery from loss of the journal.
func (l *abEntryLab) assertState(t *testing.T, p ng.FencePlan, phase ng.Phase) {
	t.Helper()
	l.mu.Lock()
	defer l.mu.Unlock()
	var snap struct {
		Version  int
		Identity ng.JournalIdentity
		Records  []ng.Record
	}
	b, err := os.ReadFile(filepath.Join(l.dir, "state.v1"))
	if err != nil || len(b) <= sha256.Size || sha256.Sum256(b[sha256.Size:]) != [sha256.Size]byte(b[:sha256.Size]) ||
		json.Unmarshal(b[sha256.Size:], &snap) != nil || snap.Version != 1 || snap.Identity != l.id || len(snap.Records) != 1 {
		t.Fatal("missing or invalid A/B route journal")
	}
	r := snap.Records[0]
	if r.Owner != p.Owner || r.Phase != phase || !r.ValidUntil.Equal(p.ValidUntil) ||
		(l.route != nil) != (phase == ng.Active || phase == ng.Prepared) || (l.route != nil && l.route.Owner != p.Owner) {
		t.Fatal("unexpected durable A/B route state")
	}
}

func (l *abEntryLab) inspect(context.Context, ng.NativeGREFence) (ng.Admission, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.expected, nil
}

func (l *abEntryLab) Observe(_ context.Context, _ ng.Owner, p ng.NativeGREPlan) (ng.Observation, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if !reflect.DeepEqual(l.expected.Plan, p) {
		return ng.Observation{}, ng.ErrNativeGREConflict
	}
	v := l.view
	v.ObservedAt = time.Now()
	return v, nil
}
func (l *abEntryLab) PrepareOwned(_ context.Context, p ng.NetlinkPlan, token string) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if token != l.view.Token || l.route != nil {
		return ng.ErrNativeGREConflict
	}
	l.route = &p
	return nil
}
func (l *abEntryLab) CheckOwned(_ context.Context, p ng.NetlinkPlan) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if !reflect.DeepEqual(l.route, &p) {
		return ng.ErrNativeGREConflict
	}
	return nil
}
func (l *abEntryLab) RemoveOwned(_ context.Context, o ng.Owner) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.route == nil || l.route.Owner != o {
		return ng.ErrNativeGREConflict
	}
	l.route = nil
	return nil
}
func (l *abEntryLab) ProbeClosed(_ context.Context, d ng.Drawing) (ng.NativeGREACK, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	o := d.Fence.Owner
	p := l.expected.Plan
	return ng.NativeGREACK{NodeID: o.NodeID, Generation: o.Generation, PlanSHA256: hex.EncodeToString(o.Digest[:]),
		Revision: p.Revision, ObservedAt: time.Now().UTC(), OuterMTU: 1500, KernelGRE: true, PeerRoute: true, Protocol47: true,
		ReturnPath: true, PMTUAndMSS: true, Egress: []ng.NativeGREEgressACK{{Source: p.Policies[0].Source, SNAT: p.Policies[0].SNAT, TCP: true, UDP: true, ICMP: true}}}, nil
}
