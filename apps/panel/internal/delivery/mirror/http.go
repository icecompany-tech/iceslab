package mirror

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/snapshot"
)

// Puller asks the api for the snapshot by long poll and hands each build to the
// mirror. The client carries the mTLS identity of this `sub`.
type Puller struct {
	client *http.Client
	url    string
	mirror *Mirror
	logger *slog.Logger
}

// NewPuller pulls from url (the api's snapshot listener) with client.
func NewPuller(client *http.Client, url string, m *Mirror, logger *slog.Logger) *Puller {
	return &Puller{client: client, url: url, mirror: m, logger: logger}
}

const (
	minBackoff = time.Second
	maxBackoff = 30 * time.Second
)

// Run pulls until ctx ends. Without the api the mirror keeps what it has (решение
// 29.10: the snapshot is served as it is).
func (p *Puller) Run(ctx context.Context) {
	backoff := minBackoff
	warned := false
	for ctx.Err() == nil {
		state := p.mirror.State()
		if state.Expiring && !warned {
			p.logger.Warn(warningMessage, "checkedAt", state.CheckedAt, "expiresAt", state.ExpiresAt)
		}
		warned = state.Expiring
		if err := p.Once(ctx); err != nil {
			if ctx.Err() != nil {
				return
			}
			p.logger.Warn("snapshot: pull failed", "err", err, "retry", backoff)
			select {
			case <-ctx.Done():
				return
			case <-time.After(backoff):
			}
			backoff = min(backoff*2, maxBackoff)
			continue
		}
		backoff = minBackoff
	}
}

// Once is one long poll: a new build applied, or nothing new.
func (p *Puller) Once(ctx context.Context) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, p.url, nil)
	if err != nil {
		return fmt.Errorf("request: %w", err)
	}
	// Said here, so the transport leaves the gzip body for Decode to check.
	req.Header.Set("Accept-Encoding", "gzip")
	have, generation, heldFormat := p.mirror.pollBase()
	nonce := uuid.NewString()
	req.Header.Set(snapshot.ReadProofHeader, nonce)
	started := p.mirror.clock.Now()
	if have != "" {
		req.Header.Set("If-None-Match", `"`+have+`"`)
	}
	res, err := p.client.Do(req)
	if err != nil {
		return fmt.Errorf("snapshot: %w", err)
	}
	defer func() { _ = res.Body.Close() }()
	kind := publisherTime
	if headers := res.Header.Values(snapshot.ReadProofHeader); len(headers) != 0 {
		if len(headers) != 1 || headers[0] != nonce {
			return ErrReadProofRequired
		}
		kind = readAfterRequest
	}
	switch res.StatusCode {
	case http.StatusNotModified:
		if have == "" || res.Header.Get("ETag") != `"`+have+`"` {
			return errors.New("snapshot: 304 without matching build")
		}
	case http.StatusOK:
	default:
		detail, _ := io.ReadAll(io.LimitReader(res.Body, 300))
		return fmt.Errorf("snapshot: HTTP %d: %s", res.StatusCode, detail)
	}
	tag := res.Header.Get("ETag")
	fingerprint := strings.Trim(tag, `"`)
	var format int
	if headers := res.Header.Values(snapshot.FormatHeader); len(headers) != 0 {
		f, err := strconv.Atoi(headers[0])
		if len(headers) != 1 || err != nil {
			return fmt.Errorf("%w: invalid snapshot format header", snapshot.ErrBroken)
		}
		format = f
		if !snapshot.SupportedFormat(f) {
			unknown := fmt.Errorf("%w: %d", snapshot.ErrUnknownFormat, f)
			return p.mirror.install(fingerprint, snapshot.Snapshot{}, unknown, started, kind, &generation)
		}
	}
	if res.StatusCode == http.StatusNotModified {
		if format != 0 && format != heldFormat {
			return fmt.Errorf("%w: confirmation format differs from held snapshot", snapshot.ErrBroken)
		}
		if heldFormat == snapshot.ProductAccessFormat {
			checked, err := productSourceCheck(res, started, kind)
			if err != nil {
				return err
			}
			return p.mirror.confirmAt(have, checked, kind, &generation)
		}
		if kind == readAfterRequest {
			return p.mirror.confirmAt(have, started, kind, &generation)
		}
		// A prior publisher cannot attest to a database read. Keep the original
		// retention deadline in that case.
		if stamp := res.Header.Get(snapshot.CheckedAtHeader); stamp != "" {
			checked, err := time.Parse(time.RFC3339Nano, stamp)
			if err != nil {
				return errors.New("snapshot: invalid confirmation time")
			}
			return p.mirror.confirmAt(have, checked, kind, &generation)
		}
		return nil
	}
	if tag != `"`+fingerprint+`"` {
		return fmt.Errorf("%w: expected a quoted entity tag", snapshot.ErrBroken)
	}
	s, err := snapshot.DecodeTagged(res.Body, fingerprint)
	if err == nil && format != 0 && format != s.Format {
		err = fmt.Errorf("%w: snapshot header and body formats differ", snapshot.ErrBroken)
	}
	checked := s.BuiltAt
	if err == nil && s.Format == snapshot.ProductAccessFormat {
		checked, err = productSourceCheck(res, started, kind)
	} else if kind == readAfterRequest {
		checked = started
	} else if stamp := res.Header.Get(snapshot.CheckedAtHeader); stamp != "" && err == nil {
		checked, err = time.Parse(time.RFC3339Nano, stamp)
	}
	if err := p.mirror.install(fingerprint, s, err, checked, kind, &generation); err != nil {
		return fmt.Errorf("snapshot: %w", err)
	}
	return nil
}

func productSourceCheck(res *http.Response, started time.Time, kind proofKind) (time.Time, error) {
	if kind != readAfterRequest {
		return time.Time{}, ErrReadProofRequired
	}
	checked, err := time.Parse(time.RFC3339Nano, res.Header.Get(snapshot.CheckedAtHeader))
	if err != nil || !started.Before(checked.Add(productAccessFreshness)) {
		return time.Time{}, fmt.Errorf("%w: managed product source read is stale or missing", snapshot.ErrBroken)
	}
	// A publisher timestamp can only shorten the window measured by the sub.
	if checked.Before(started) {
		return checked, nil
	}
	return started, nil
}
