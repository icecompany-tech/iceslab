package snapshot

import (
	"context"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
)

// FormatHeader names the format of the stream before it is read.
const FormatHeader = "X-Snapshot-Format"

const CheckedAtHeader = "X-Snapshot-Checked-At"

// ReadProofHeader binds a response to a source read begun after this request.
const ReadProofHeader = "X-Snapshot-Read-Proof"

func setSnapshotHeaders(h http.Header, fingerprint string, format int, checked time.Time) {
	h.Set(FormatHeader, strconv.Itoa(format))
	h.Set("ETag", `"`+fingerprint+`"`)
	h.Set(CheckedAtHeader, checked.UTC().Format(time.RFC3339Nano))
}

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
		nonce := r.Header.Get(ReadProofHeader)
		if nonce != "" && (len(nonce) != 36 || uuid.Validate(nonce) != nil) {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		barrier := p.started.Load()
		have := strings.Trim(r.Header.Get("If-None-Match"), `"`)
		ctx, cancel := context.WithTimeout(r.Context(), hold)
		defer cancel()
		built, ok := p.Await(ctx, have)
		var checked time.Time
		if nonce != "" {
			var err error
			built, checked, err = p.readAfter(r.Context(), barrier)
			if err != nil {
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			w.Header().Set(ReadProofHeader, nonce)
			if built.Fingerprint == have {
				setSnapshotHeaders(w.Header(), have, built.Format, checked)
				w.WriteHeader(http.StatusNotModified)
				return
			}
		} else if !ok {
			if at, format, confirmed := p.confirmation(have); confirmed {
				setSnapshotHeaders(w.Header(), have, format, at)
				w.WriteHeader(http.StatusNotModified)
				return
			}
			built = p.Current()
			if built == nil {
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
		}
		h := w.Header()
		if nonce == "" {
			checked = built.BuiltAt
			if at, _, ok := p.confirmation(built.Fingerprint); ok {
				checked = at
			}
		}
		setSnapshotHeaders(h, built.Fingerprint, built.Format, checked)
		h.Set("Content-Type", "application/x-ndjson")
		h.Set("Content-Encoding", "gzip")
		h.Set("Content-Length", strconv.Itoa(len(built.Body)))
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(built.Body)
	})
}
