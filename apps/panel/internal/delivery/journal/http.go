package journal

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

const Path = "/v1/subscription/journal"

type eventList []event

// Many small JSON objects fit into a single byte-limited message. Count
// before allocating events to keep the receiver's working set bounded.
func (list *eventList) UnmarshalJSON(raw []byte) error {
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	open, err := d.Token()
	if err != nil || open != json.Delim('[') {
		return errors.New("invalid journal events")
	}
	events := make(eventList, 0, maxBatch)
	for d.More() {
		if len(events) == maxBatch {
			return errors.New("journal batch exceeds count limit")
		}
		var e event
		if err := d.Decode(&e); err != nil {
			return fmt.Errorf("invalid journal event: %w", err)
		}
		events = append(events, e)
	}
	closeArray, err := d.Token()
	if err != nil || closeArray != json.Delim(']') {
		return errors.New("invalid journal events")
	}
	*list = events
	return nil
}

type receiver func(context.Context, batch) error

// NewHandler belongs on the API role's authenticated internal mTLS listener.
func NewHandler(pool *pgxpool.Pool, enroll EnrollFunc) http.Handler {
	return receiver(store{pool: pool, enroll: enroll}.accept)
}

func (h *History) Run(ctx context.Context, client *http.Client, endpoint string) error {
	return h.q.run(ctx, client, endpoint, h.confirm)
}

func (tx *Transfer) WriteFile(w http.ResponseWriter, body string) {
	tx.once.Do(func() {
		complete := false
		defer func() { tx.finish(complete) }()
		n, err := io.WriteString(w, body)
		complete = err == nil && n == len(body) && http.NewResponseController(w).Flush() == nil
	})
}

func (receive receiver) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != Path {
		http.NotFound(w, r)
		return
	}
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", "POST")
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	var b batch
	// An escaped JSON control character can occupy six bytes per UA byte.
	r.Body = http.MaxBytesReader(w, r.Body, maxBatch*(6*maxAgentBytes+4096))
	if err := decodeOne(r.Body, &b); err != nil || !b.valid() {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	if err := receive(r.Context(), b); err != nil {
		w.WriteHeader(http.StatusServiceUnavailable)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(ack{Stream: b.Stream, Through: b.Events[len(b.Events)-1].Sequence})
}

func decodeOne(r io.Reader, target any) error {
	d := json.NewDecoder(r)
	d.DisallowUnknownFields()
	if err := d.Decode(target); err != nil {
		return fmt.Errorf("invalid journal message: %w", err)
	}
	if err := d.Decode(&struct{}{}); err != io.EOF {
		return errors.New("unexpected journal message suffix")
	}
	return nil
}

// Run maintains one POST in flight and retries an unconfirmed prefix. A
// broken link leaves the public request path free to serve the current mirror.
func (q *Queue) Run(ctx context.Context, client *http.Client, endpoint string) error {
	return q.run(ctx, client, endpoint, func(seq int64) error { q.confirm(seq); return nil })
}

func (q *Queue) run(ctx context.Context, client *http.Client, endpoint string, confirm func(int64) error) error {
	u, err := url.Parse(endpoint)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || u.Path != Path || u.RawQuery != "" || u.Fragment != "" || client == nil {
		return errors.New("invalid internal journal endpoint")
	}
	q.mu.Lock()
	if q.running {
		q.mu.Unlock()
		return errors.New("journal sender is already running")
	}
	q.running = true
	q.mu.Unlock()
	defer func() { q.mu.Lock(); q.running = false; q.mu.Unlock() }()
	// Never follow a redirect with device observations or a client certificate.
	hc := *client
	hc.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	delay := time.Second
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-q.wake:
		case <-tick.C:
		}
		for ctx.Err() == nil {
			b := q.peek()
			if len(b.Events) == 0 {
				break
			}
			// Keep the copied prefix through retries. The bounded ring can
			// wrap while the receiver is unavailable or its ACK is lost.
			for post(ctx, &hc, endpoint, b) != nil {
				select {
				case <-ctx.Done():
					return nil
				case <-time.After(delay):
				}
				delay = min(delay*2, 30*time.Second)
			}
			delay = time.Second
			if err := confirm(b.Events[len(b.Events)-1].Sequence); err != nil {
				return err
			}
		}
	}
}

func post(ctx context.Context, c *http.Client, endpoint string, b batch) error {
	data, err := json.Marshal(b)
	if err != nil {
		return errors.New("cannot encode journal batch")
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(data))
	if err != nil {
		return errors.New("cannot create journal request")
	}
	req.Header.Set("Content-Type", "application/json")
	res, err := c.Do(req)
	if err != nil {
		return errors.New("journal receiver unavailable")
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode != http.StatusOK {
		return errors.New("journal receiver did not commit")
	}
	var a ack
	raw, err := io.ReadAll(io.LimitReader(res.Body, 1025))
	if err != nil || len(raw) > 1024 || decodeOne(bytes.NewReader(raw), &a) != nil || a.Stream != b.Stream || a.Through != b.Events[len(b.Events)-1].Sequence {
		return errors.New("invalid journal acknowledgement")
	}
	return nil
}
