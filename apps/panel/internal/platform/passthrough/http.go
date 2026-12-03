// Package passthrough hands the old backend everything not served here. The request
// and the answer go through unchanged, the body in both directions as a stream,
// with one exception: X-Forwarded-For becomes the one address the edge decided is
// the client. The old backend then has one hop count, this process (01-target.md,
// rule 7), and the chain's length is decided in one place.
package passthrough

import (
	"errors"
	"log/slog"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"time"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/httpjson"
)

const dialTimeout = 5 * time.Second

// New makes the handler. clientOf reads who the client is off a request.
func New(backend *url.URL, clientOf func(*http.Request) string, logger *slog.Logger) http.Handler {
	transport := &http.Transport{
		DialContext:           (&net.Dialer{Timeout: dialTimeout}).DialContext,
		MaxIdleConns:          256,
		MaxIdleConnsPerHost:   256,
		IdleConnTimeout:       90 * time.Second,
		ResponseHeaderTimeout: 0,
		// The answer goes back as the backend compressed it, or did not.
		DisableCompression: true,
		ForceAttemptHTTP2:  false,
	}
	return &httputil.ReverseProxy{
		Transport:     transport,
		FlushInterval: -1,
		Rewrite: func(pr *httputil.ProxyRequest) {
			// The URL fields one by one, not SetURL: a path is not to be joined,
			// cleaned or re-escaped on its way through.
			pr.Out.URL.Scheme = backend.Scheme
			pr.Out.URL.Host = backend.Host
			// Rewrite drops what it cannot parse from the query, ";" among it, before it
			// runs. Nothing here reads the query, so it goes on as it came.
			pr.Out.URL.RawQuery = pr.In.URL.RawQuery
			pr.Out.Host = pr.In.Host
			pr.Out.Header.Set("X-Forwarded-For", clientOf(pr.In))
			// Rewrite strips these before it runs; they are the proxy in front's
			// to say and the old backend's to read.
			for _, name := range []string{"X-Forwarded-Host", "X-Forwarded-Proto", "Forwarded"} {
				if v, ok := pr.In.Header[name]; ok {
					pr.Out.Header[name] = v
				}
			}
		},
		// No URL here or in the log: subscription and bootstrap paths carry tokens
		// (PRIVACY.md:37-47).
		ErrorHandler: func(w http.ResponseWriter, _ *http.Request, err error) {
			logger.Error("passthrough: old backend did not answer", "kind", kindOf(err))
			httpjson.Write(w, http.StatusBadGateway, map[string]any{
				"error":   "PANEL_UNAVAILABLE",
				"message": "The panel backend did not answer, try again",
			})
		},
		ErrorLog: slog.NewLogLogger(logger.Handler(), slog.LevelDebug),
	}
}

func kindOf(err error) string {
	var op *net.OpError
	if errors.As(err, &op) {
		return op.Op
	}
	return "other"
}
