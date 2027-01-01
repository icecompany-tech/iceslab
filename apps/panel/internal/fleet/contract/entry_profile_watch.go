package contract

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"
	wire "github.com/icecompany-tech/iceslab/packages/contract"
)

type profileLifetimeKey struct{}

// A River job ends at ACK. Its profile monitor must instead end with
// the membership worker, the authenticated connection or supersession.
func WithProfileLifetime(ctx context.Context) context.Context {
	return context.WithValue(ctx, profileLifetimeKey{}, ctx)
}

func grantsChainProfile(d wire.EntryDrawing) bool {
	var rules []struct{ OutboundTag string }
	if json.Unmarshal(d.RoutingRules, &rules) != nil {
		return true
	}
	for _, r := range rules {
		if strings.HasPrefix(r.OutboundTag, "cascade-link-out-chain-d") && strings.Contains(r.OutboundTag, "-p") {
			return true
		}
	}
	return false
}

// The first line carries the normal mTLS command or receipt. After
// that a single pulse may be outstanding. No application data or keys
// are sent on the pulse channel. Never retry via an older agent route.
func (t *UserTransport) watchEntry(ctx, lifetime context.Context, node uuid.UUID, cmd reconcileUserCommand, entry reconcileEntryCommand, digest string) error {
	frame, err := json.Marshal(entry)
	if err != nil || len(frame) > 1<<20 {
		return errInvalidUserCommand
	}
	path := "/reconcileEntryUserWatchedProfiled"
	if cmd.Add.Credentials.AmneziaWGAllowedIP != "" || cmd.Add.Credentials.AmneziaWGAllowedIP3 != "" {
		path = "/v2" + path
	}
	stream, cancel := context.WithCancel(lifetime)
	stop := context.AfterFunc(ctx, cancel)
	timer := time.AfterFunc(userAgentTimeout, cancel)
	reader, writer := io.Pipe()
	// An older HTTP/1 peer may wait for EOF before returning a refusal.
	// Cancelling a request does not unblock an io.Pipe read on its own.
	context.AfterFunc(stream, func() {
		_ = writer.CloseWithError(stream.Err())
		_ = reader.CloseWithError(stream.Err())
	})
	attached := false
	defer func() {
		if !attached {
			stop()
			timer.Stop()
			cancel()
			_ = reader.Close()
			_ = writer.Close()
		}
	}()
	go func() {
		if _, e := writer.Write(append(frame, '\n')); e != nil {
			cancel()
		}
	}()
	resp, err := t.requestAgent(stream, node, http.MethodPost, path, reader)
	if err != nil {
		return ErrAgentUnconfirmed
	}
	defer func() {
		if !attached {
			cancel()
			_ = resp.Body.Close()
		}
	}()
	if resp.StatusCode == 404 || resp.StatusCode == 405 || resp.StatusCode == 501 {
		if strings.HasPrefix(path, "/v2/") {
			return ErrAgentAWGUnsupported
		}
		return ErrAgentUnsupported
	}
	if resp.StatusCode == 409 || resp.StatusCode == 503 {
		_ = writer.Close()
		data, e := io.ReadAll(io.LimitReader(resp.Body, maxUserAckBytes+1))
		if e == nil && len(data) <= maxUserAckBytes {
			fields, valid := agentFields(data, false, "error")
			if valid && resp.StatusCode == 409 && agentString(fields["error"]) == "ENTRY_STATE_CONFLICT" {
				return ErrAgentEntryStateConflict
			}
			if valid && resp.StatusCode == 503 && agentString(fields["error"]) == "AWG_CHECK_UNAVAILABLE" {
				return ErrAgentAWGCheckUnavailable
			}
		}
	}
	if resp.StatusCode != 200 || !profileReceipt(path, resp.Header) {
		return ErrAgentUnconfirmed
	}
	markers := resp.Header.Values("X-IceSlab-AWG-Check")
	if len(markers) != 1 || markers[0] != "1" {
		return ErrAgentUnconfirmed
	}
	b := bufio.NewReaderSize(resp.Body, maxUserAckBytes+1)
	line, e := b.ReadSlice('\n')
	if e != nil || len(line) > maxUserAckBytes || !userAcknowledged(line, cmd, digest) {
		return ErrAgentUnconfirmed
	}
	pulse := func() bool {
		if _, err := writer.Write([]byte{'.'}); err != nil {
			return false
		}
		v, err := b.ReadByte()
		return err == nil && v == '.'
	}
	if !pulse() || !timer.Stop() || !stop() || stream.Err() != nil {
		return ErrAgentUnconfirmed
	}
	attached = true
	go func() {
		defer cancel()
		defer func() { _ = resp.Body.Close() }()
		defer func() { _ = writer.Close() }()
		defer func() { _ = reader.Close() }()
		tick := time.NewTicker(time.Second)
		defer tick.Stop()
		for {
			select {
			case <-stream.Done():
				return
			case <-tick.C:
			}
			limit := time.AfterFunc(5*time.Second, cancel)
			ok := pulse()
			if !limit.Stop() || !ok {
				return
			}
		}
	}()
	return nil
}
