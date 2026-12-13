package steps

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

type featureTransport func(*http.Request) (*http.Response, error)

func (f featureTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}

func TestSnapshotBeforeFirstRequest(t *testing.T) {
	for _, field := range []string{"stale", "builtAt", "checkedAt"} {
		t.Run(field, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				start := time.Now()
				checks, requests := 0, 0
				client := &http.Client{Transport: featureTransport(func(r *http.Request) (*http.Response, error) {
					code, body := 200, ""
					switch r.URL.String() {
					case "http://127.0.0.1:3100/-/live":
						checks++
						if r.Header.Get("Authorization") != "" {
							t.Fatal("operator credentials sent to subscription health endpoint")
						}
						built, checked := start, start
						switch field {
						case "builtAt":
							built = time.Now()
						case "checkedAt":
							checked = time.Now()
						}
						body = fmt.Sprintf(`{"builtAt":%q,"checkedAt":%q}`, built.Format(time.RFC3339Nano), checked.Format(time.RFC3339Nano))
					case "https://panel.invalid/sub/test":
						requests++
						code = http.StatusTooManyRequests
					default:
						t.Fatal("unexpected HTTP request")
					}
					return &http.Response{StatusCode: code, Body: io.NopCloser(strings.NewReader(body))}, nil
				})}
				w := world{p: &panel{base: "https://panel.invalid", client: client, token: "operator"}, waitForFixture: true}
				a, err := w.fetch(t.Context(), "test", "", "")
				if field == "stale" {
					if !errors.Is(err, context.DeadlineExceeded) || requests != 0 {
						t.Fatalf("stale mirror: requests=%d err=%v", requests, err)
					}
					return
				}
				if err != nil || a.status != http.StatusTooManyRequests || checks != 2 || requests != 1 || w.waitForFixture {
					t.Fatalf("status=%d checks=%d requests=%d err=%v", a.status, checks, requests, err)
				}
			})
		})
	}
}
