package contract

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	wire "github.com/icecompany-tech/iceslab/packages/contract"
)

// ErrNativeGREPrepareConflict marks an explicit refusal of Prepare. A lost
// reply is unconfirmed too, but cannot establish that the agent refused.
var ErrNativeGREPrepareConflict = fmt.Errorf("%w: native GRE prepare conflict", ErrAgentUnconfirmed)

// ErrNativeGREAttemptMismatch distinguishes a complete receipt for another
// attempt from a lost response. Both leave the command unconfirmed.
var ErrNativeGREAttemptMismatch = fmt.Errorf("%w: native GRE receipt for another attempt", ErrAgentUnconfirmed)

// NativeGRETransport shares the registered mTLS target and bounded response
// reader. It never retries an ambiguous write or selects a proxy route.
type NativeGRETransport struct{ Agents *UserTransport }

func validNativeFence(f wire.NativeGREFence) bool {
	rev, err := strconv.ParseUint(f.Revision, 10, 63)
	if err != nil || rev == 0 || strconv.FormatUint(rev, 10) != f.Revision || len(f.PlanSHA256) != 64 || strings.ToLower(f.PlanSHA256) != f.PlanSHA256 {
		return false
	}
	_, err = hex.DecodeString(f.PlanSHA256)
	return err == nil && (f.Side == wire.NativeGREEntry || f.Side == wire.NativeGREExit) &&
		f.LinkID != uuid.Nil && f.NodeID != uuid.Nil && f.AttemptID != uuid.Nil && f.Generation != uuid.Nil && !f.ValidUntil.IsZero()
}

func (t NativeGRETransport) post(ctx context.Context, f wire.NativeGREFence, path string, body any) ([]byte, error) {
	if t.Agents == nil || !validNativeFence(f) {
		return nil, ErrAgentUnconfirmed
	}
	// A late withdrawal must still install its terminal fence on the agent.
	if path != wire.NativeGRERevokePath {
		if !time.Now().Before(f.ValidUntil) {
			return nil, ErrAgentUnconfirmed
		}
		var cancel context.CancelFunc
		ctx, cancel = context.WithDeadline(ctx, f.ValidUntil)
		defer cancel()
	}
	r, err := t.Agents.exchange(ctx, f.NodeID, "POST", path, body)
	if err != nil {
		return nil, err
	}
	return r.body, nil
}

func (t NativeGRETransport) echo(ctx context.Context, f wire.NativeGREFence, path string, body any) (wire.NativeGREFence, error) {
	b, err := t.post(ctx, f, path, body)
	if err != nil {
		return wire.NativeGREFence{}, err
	}
	var ack wire.NativeGREFence
	if _, ok := agentFields(b, true, "side", "linkId", "attemptId", "nodeId", "generation", "revision", "planSha256", "validUntil"); !ok || json.Unmarshal(b, &ack) != nil || !ack.ValidUntil.Equal(f.ValidUntil) {
		return wire.NativeGREFence{}, ErrAgentUnconfirmed
	}
	ack.ValidUntil = f.ValidUntil
	if ack != f {
		if ack.AttemptID != uuid.Nil && ack.AttemptID != f.AttemptID {
			expected := f
			expected.AttemptID = ack.AttemptID
			if ack == expected {
				return wire.NativeGREFence{}, ErrNativeGREAttemptMismatch
			}
		}
		return wire.NativeGREFence{}, ErrAgentUnconfirmed
	}
	return ack, nil
}

func (t NativeGRETransport) Prepare(ctx context.Context, cmd wire.NativeGREPrepareRequest) (wire.NativeGREFence, error) {
	p, f := cmd.Plan, cmd.Fence
	end := p.Entry
	if f.Side == wire.NativeGREExit {
		end = p.Exit
	}
	sum, err := p.Digest()
	if err != nil || sum != f.PlanSHA256 || p.LinkID != f.LinkID || p.AttemptID != f.AttemptID || p.Revision != f.Revision || !p.ValidUntil.Equal(f.ValidUntil) || end.NodeID != f.NodeID || end.Generation != f.Generation {
		return wire.NativeGREFence{}, ErrAgentUnconfirmed
	}
	return t.echo(ctx, f, wire.NativeGREPreparePath, cmd)
}

func (t NativeGRETransport) Commit(ctx context.Context, cmd wire.NativeGRECommitRequest) (wire.NativeGREFence, error) {
	f := cmd.Fence
	other := cmd.ExitCommitted
	if f.Side == wire.NativeGREEntry {
		if other == nil || !validNativeFence(*other) || other.Side != wire.NativeGREExit || other.NodeID == f.NodeID || other.LinkID != f.LinkID || other.AttemptID != f.AttemptID || other.Revision != f.Revision || other.PlanSHA256 != f.PlanSHA256 || !other.ValidUntil.Equal(f.ValidUntil) || !matchNativeProbe(*other, cmd.ExitProbe) || !matchNativeProbe(f, cmd.EntryProbe) {
			return wire.NativeGREFence{}, ErrAgentUnconfirmed
		}
	} else if other != nil || !matchNativeProbe(f, cmd.ExitProbe) || cmd.EntryProbe.NodeID == f.NodeID || cmd.EntryProbe.NodeID == uuid.Nil || cmd.EntryProbe.Generation == uuid.Nil || cmd.EntryProbe.PlanSHA256 != f.PlanSHA256 || cmd.EntryProbe.Revision != f.Revision {
		return wire.NativeGREFence{}, ErrAgentUnconfirmed
	}
	return t.echo(ctx, f, wire.NativeGRECommitPath, cmd)
}

func (t NativeGRETransport) Revoke(ctx context.Context, f wire.NativeGREFence) (wire.NativeGREFence, error) {
	return t.echo(ctx, f, wire.NativeGRERevokePath, f)
}

func matchNativeProbe(f wire.NativeGREFence, ack wire.NativeGREACK) bool {
	return ack.NodeID == f.NodeID && ack.Generation == f.Generation && ack.PlanSHA256 == f.PlanSHA256 && ack.Revision == f.Revision
}

// Probe authenticates the ACK and verifies its exact JSON shape. The
// coordinator verifies the path evidence against both sides of the plan.
func (t NativeGRETransport) Probe(ctx context.Context, f wire.NativeGREFence) (wire.NativeGREACK, error) {
	b, err := t.post(ctx, f, wire.NativeGREProbePath, f)
	if err != nil {
		return wire.NativeGREACK{}, err
	}
	fields, ok := agentFields(b, true, "nodeId", "generation", "planSha256", "revision", "observedAt", "outerMtu", "kernelGre", "peerRoute", "protocol47", "returnPath", "pmtuAndMss", "egress")
	var ack wire.NativeGREACK
	var rows []json.RawMessage
	if !ok || json.Unmarshal(b, &ack) != nil || !matchNativeProbe(f, ack) || json.Unmarshal(fields["egress"], &rows) != nil || len(rows) == 0 {
		return wire.NativeGREACK{}, ErrAgentUnconfirmed
	}
	for _, row := range rows {
		if _, ok := agentFields(row, true, "source", "snat", "tcp", "udp", "icmp"); !ok {
			return wire.NativeGREACK{}, ErrAgentUnconfirmed
		}
	}
	return ack, nil
}
