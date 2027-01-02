// Package steps is the panel's language for scenarios (03-domain.md, section 2): the
// words of features/*.feature bound to calls of the panel's HTTP API. The panel is
// whatever PANEL_URL points at, the old backend or iceslab api in front of it, so
// one scenario checks both (codex, BDD, parity).
package steps

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"time"
)

// panel is one scenario's client of the panel's API.
type panel struct {
	base   string
	client *http.Client
	// forwardedFor is this scenario's own client address. The panel's limits count
	// per address (5 sign-ins and 100 requests a minute), and scenarios of one run
	// would otherwise share one budget. Both setups of the stand trust one hop.
	forwardedFor string
	token        string
}

type answer struct {
	status int
	body   []byte
	header http.Header
}

func (a answer) decode(into any) error {
	if err := json.Unmarshal(a.body, into); err != nil {
		return fmt.Errorf("answer %d is not the JSON expected: %w (%.200s)", a.status, err, a.body)
	}
	return nil
}

// maxWaitOnLimit bounds how long a request waits out the panel's rate limit.
const maxWaitOnLimit = 70 * time.Second

func (p *panel) do(ctx context.Context, method, path string, body any, headers map[string]string) (answer, error) {
	deadline := time.Now().Add(maxWaitOnLimit)
	for {
		a, err := p.once(ctx, method, path, body, headers)
		if err != nil || a.status != http.StatusTooManyRequests || time.Now().After(deadline) {
			return a, err
		}
		// The panel says how long to wait; a scenario waits rather than fails.
		wait := 5 * time.Second
		if s, err := strconv.Atoi(a.header.Get("Retry-After")); err == nil && s > 0 {
			wait = time.Duration(s)*time.Second + 500*time.Millisecond
		}
		select {
		case <-ctx.Done():
			return a, fmt.Errorf("waiting out the rate limit: %w", ctx.Err())
		case <-time.After(wait):
		}
	}
}

func (p *panel) once(ctx context.Context, method, path string, body any, headers map[string]string) (answer, error) {
	var reader io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return answer{}, fmt.Errorf("encode: %w", err)
		}
		reader = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, p.base+path, reader)
	if err != nil {
		return answer{}, fmt.Errorf("request: %w", err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if p.token != "" {
		req.Header.Set("Authorization", "Bearer "+p.token)
	}
	req.Header.Set("X-Forwarded-For", p.forwardedFor)
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	res, err := p.client.Do(req)
	if err != nil {
		return answer{}, fmt.Errorf("%s %s: %w", method, path, err)
	}
	defer func() { _ = res.Body.Close() }()
	raw, err := io.ReadAll(res.Body)
	if err != nil {
		return answer{}, fmt.Errorf("%s %s: %w", method, path, err)
	}
	return answer{status: res.StatusCode, body: raw, header: res.Header}, nil
}

// must is a call that has to succeed for the scenario to go on.
func (p *panel) must(ctx context.Context, method, path string, body, into any) error {
	a, err := p.do(ctx, method, path, body, nil)
	if err != nil {
		return err
	}
	if a.status >= http.StatusMultipleChoices {
		return fmt.Errorf("%s %s: %d %.300s", method, path, a.status, a.body)
	}
	if into == nil {
		return nil
	}
	return a.decode(into)
}

// signIn opens the operator's session, registering the first admin on an empty panel.
func (p *panel) signIn(ctx context.Context, user, password string) error {
	var status struct {
		Registration struct {
			Enabled bool `json:"enabled"`
		} `json:"registration"`
	}
	if err := p.must(ctx, http.MethodGet, "/api/auth/status", nil, &status); err != nil {
		return err
	}
	creds := map[string]string{"username": user, "password": password}
	if status.Registration.Enabled {
		if err := p.must(ctx, http.MethodPost, "/api/auth/register", creds, nil); err != nil {
			return err
		}
	}
	var out struct {
		Token string `json:"token"`
	}
	if err := p.must(ctx, http.MethodPost, "/api/auth/login", creds, &out); err != nil {
		return err
	}
	if out.Token == "" {
		return errors.New("login answered no token")
	}
	p.token = out.Token
	return nil
}

// eventually repeats check until it passes or the time is up; the panel works in
// the background (polls every 15-45 s), so a scenario waits for it as a person would.
func eventually(ctx context.Context, within time.Duration, check func() error) error {
	deadline := time.Now().Add(within)
	for {
		err := check()
		if err == nil {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("not within %s: %w", within, err)
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("%w: %w", ctx.Err(), err)
		case <-time.After(2 * time.Second):
		}
	}
}
