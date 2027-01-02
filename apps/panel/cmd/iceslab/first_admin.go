package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/netip"
	"strings"
	"time"
	"unicode/utf8"
)

// The password arrives on stdin. Never echo a response, credentials or a request body.
func firstAdmin(ctx context.Context, listen, username string, input io.Reader) error {
	addr, err := netip.ParseAddrPort(listen)
	if err != nil || !addr.Addr().IsLoopback() || addr.Addr().Zone() != "" || addr.Port() == 0 {
		return errors.New("first admin requires a numeric loopback listener")
	}
	raw, err := io.ReadAll(io.LimitReader(input, 515))
	if err != nil || len(raw) > 514 || !utf8.Valid(raw) {
		return errors.New("invalid first admin password input")
	}
	password := strings.TrimSuffix(strings.TrimSuffix(string(raw), "\n"), "\r")
	if strings.ContainsAny(password, "\r\n") || utf8.RuneCountInString(password) < 8 || utf8.RuneCountInString(password) > 128 {
		return errors.New("expected one password of 8 to 128 characters on stdin")
	}
	body, err := json.Marshal(map[string]string{"username": username, "password": password})
	if err != nil {
		return errors.New("cannot encode first admin request")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://"+addr.String()+"/api/auth/register", bytes.NewReader(body))
	if err != nil {
		return errors.New("cannot construct first admin request")
	}
	req.Header.Set("Content-Type", "application/json")
	client := &http.Client{
		Timeout:       15 * time.Second,
		Transport:     &http.Transport{DisableKeepAlives: true},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	res, err := client.Do(req)
	if err != nil {
		return errors.New("cannot confirm first admin registration; check the local API before retrying")
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode != http.StatusCreated {
		return fmt.Errorf("first admin registration refused (HTTP %d)", res.StatusCode)
	}
	return nil
}
