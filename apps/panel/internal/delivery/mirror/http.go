package mirror

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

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
	for ctx.Err() == nil {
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
	if have := p.mirror.Fingerprint(); have != "" {
		req.Header.Set("If-None-Match", `"`+have+`"`)
	}
	res, err := p.client.Do(req)
	if err != nil {
		return fmt.Errorf("snapshot: %w", err)
	}
	defer func() { _ = res.Body.Close() }()
	switch res.StatusCode {
	case http.StatusNotModified:
		return nil
	case http.StatusOK:
	default:
		detail, _ := io.ReadAll(io.LimitReader(res.Body, 300))
		return fmt.Errorf("snapshot: HTTP %d: %s", res.StatusCode, detail)
	}
	fingerprint := strings.Trim(res.Header.Get("ETag"), `"`)
	// The header says the format before a byte of the body is read: a newer api is
	// an alarm, not a broken stream.
	if f, err := strconv.Atoi(res.Header.Get(snapshot.FormatHeader)); err == nil && f != snapshot.FormatVersion {
		unknown := fmt.Errorf("%w: %d, this build reads %d", snapshot.ErrUnknownFormat, f, snapshot.FormatVersion)
		p.mirror.Apply(fingerprint, snapshot.Snapshot{}, unknown)
		// An error, so Run waits before asking again: the api answers at once.
		return unknown
	}
	s, err := snapshot.Decode(res.Body)
	p.mirror.Apply(fingerprint, s, err)
	if err != nil {
		return fmt.Errorf("snapshot: %w", err)
	}
	return nil
}
