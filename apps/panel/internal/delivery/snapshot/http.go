package snapshot

import (
	"context"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// FormatHeader names the format of the stream before it is read.
const FormatHeader = "X-Snapshot-Format"

// Handler serves the snapshot to `sub` by long poll: the request names what it holds
// in If-None-Match and is answered when the content differs, or after hold with 304.
// The listener in front of it is mTLS (01-target.md, «Подписка»), app sets it up.
func Handler(p *Publisher, hold time.Duration) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			w.Header().Set("Allow", http.MethodGet)
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		have := strings.Trim(r.Header.Get("If-None-Match"), `"`)
		ctx, cancel := context.WithTimeout(r.Context(), hold)
		defer cancel()
		built, ok := p.Await(ctx, have)
		if !ok {
			if have != "" {
				w.Header().Set("ETag", `"`+have+`"`)
			}
			w.WriteHeader(http.StatusNotModified)
			return
		}
		h := w.Header()
		h.Set("ETag", `"`+built.Fingerprint+`"`)
		h.Set(FormatHeader, strconv.Itoa(FormatVersion))
		h.Set("Content-Type", "application/x-ndjson")
		h.Set("Content-Encoding", "gzip")
		h.Set("Content-Length", strconv.Itoa(len(built.Body)))
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(built.Body)
	})
}
