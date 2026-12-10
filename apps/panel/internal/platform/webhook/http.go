// Package webhook delivers a single signed JSON event to a configured destination.
// The caller owns the durable queue, retries, and the attempt timestamp.
package webhook

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/httpjson"
)

// Sender only resolves opaque destination IDs from its immutable configuration.
type Sender struct {
	targets map[string]string
	secret  []byte
	client  *http.Client
}

func New(urls []string, secret string) *Sender {
	transport := &http.Transport{ForceAttemptHTTP2: true, MaxIdleConns: 8, IdleConnTimeout: 30 * time.Second, MaxResponseHeaderBytes: 64 << 10}
	s := &Sender{secret: []byte(secret), targets: make(map[string]string, len(urls)), client: &http.Client{
		Timeout: 5 * time.Second, Transport: transport,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
	for _, raw := range urls {
		id := DestinationID(raw)
		s.targets[id] = raw
	}
	return s
}

// DestinationID ties a queued delivery to the configured URL across list reorders.
func DestinationID(raw string) string {
	sum := sha256.Sum256([]byte(raw))
	return "webhook:" + hex.EncodeToString(sum[:])
}

// Ready checks whether this worker can deliver without changing the identity or
// weakening the signing policy captured at enqueue. Key rotation uses the current key.
func (s *Sender) Ready(id string, requiresSignature bool) bool {
	_, configured := s.targets[id]
	return configured && (!requiresSignature || len(s.secret) > 0)
}

// Send mirrors lib/notify/webhook.ts. The domain supplies an ordered data DTO
// with bigint values represented as decimal strings. Errors are safe to persist.
func (s *Sender) Send(ctx context.Context, id, event string, at time.Time, data any) error {
	raw, ok := s.targets[id]
	if !ok {
		return errors.New("webhook destination removed")
	}
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" || u.User != nil || (u.Scheme != "https" && u.Scheme != "http") {
		return errors.New("invalid webhook destination")
	}
	ms := at.UnixMilli()
	body, err := httpjson.Marshal(struct {
		Event     string `json:"event"`
		Timestamp int64  `json:"timestamp"`
		Data      any    `json:"data"`
	}{event, ms, data})
	if err != nil || len(body) > 64<<10 {
		return errors.New("invalid webhook payload")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, raw, bytes.NewReader(body))
	if err != nil {
		return errors.New("invalid webhook request")
	}
	stamp := strconv.FormatInt(ms, 10)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Iceslab-Event", event)
	req.Header.Set("X-Iceslab-Timestamp", stamp)
	if len(s.secret) > 0 {
		mac := hmac.New(sha256.New, s.secret)
		mac.Write([]byte(stamp + "."))
		mac.Write(body)
		req.Header.Set("X-Iceslab-Signature", hex.EncodeToString(mac.Sum(nil)))
	}
	resp, err := s.client.Do(req)
	if err != nil {
		return errors.New("webhook request failed")
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("webhook returned HTTP %d", resp.StatusCode)
	}
	return nil
}
