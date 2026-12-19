// Package telegram is the transport to the operator's Telegram chat: it sends a text
// and nothing more. What to send and when is the Alerts context's (03-domain.md,
// section 3); the edge sends its trap alert through it. A caller does not ask
// whether it is configured and a failure does not reach the caller
// (lib/notify/telegram-notify.ts).
package telegram

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"time"
)

const sendTimeout = 5 * time.Second

// Sender sends to one chat. Empty token or chat means nothing is sent.
type Sender struct {
	token   string
	chat    string
	baseURL string
	client  *http.Client
	logger  *slog.Logger
}

// New makes a sender to Telegram.
func New(token, chat string, logger *slog.Logger) *Sender {
	return NewAt("https://api.telegram.org", token, chat, logger)
}

// NewAt makes a sender to another address of the same API.
func NewAt(baseURL, token, chat string, logger *slog.Logger) *Sender {
	return &Sender{
		token:   token,
		chat:    chat,
		baseURL: baseURL,
		client:  &http.Client{Timeout: sendTimeout, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }},
		logger:  logger,
	}
}

// Alert sends in the background: the request that raised it does not wait.
func (t *Sender) Alert(text string) {
	if t.token == "" || t.chat == "" {
		return
	}
	go func() {
		if err := t.Send(context.Background(), text); err != nil {
			t.logger.Warn("telegram: alert not sent", "err", err)
		}
	}()
}

// Send performs one attempt for a durable worker. Errors are safe to log.
func (t *Sender) Send(ctx context.Context, text string) error {
	if t.token == "" || t.chat == "" {
		return fmt.Errorf("telegram destination is not configured")
	}
	body, err := json.Marshal(map[string]any{
		"chat_id":                  t.chat,
		"text":                     text,
		"parse_mode":               "Markdown",
		"disable_web_page_preview": true,
	})
	if err != nil {
		return fmt.Errorf("encode: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, t.baseURL+"/bot"+t.token+"/sendMessage", bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("invalid Telegram request")
	}
	req.Header.Set("Content-Type", "application/json")
	res, err := t.client.Do(req)
	if err != nil {
		// The URL holds the token: only the kind of failure goes on.
		return fmt.Errorf("send failed: %T", err)
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode < http.StatusOK || res.StatusCode >= http.StatusMultipleChoices {
		return fmt.Errorf("telegram returned HTTP %d", res.StatusCode)
	}
	return nil
}
