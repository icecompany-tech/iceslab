package xray

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"time"

	"github.com/icecompany-tech/iceslab/apps/node/internal/dto"
)

type torrentRecorder struct {
	url, dir     string
	server       *http.Server
	mu           sync.Mutex
	until        time.Time
	partialUntil time.Time
	samples      map[string]dto.TorrentSample
}

// Only the native pinned core supports the routing-rule webhook. The socket
// and its parent directory are private to the service account. No access log
// is enabled and no destination or peer address is retained.
func (a *Adapter) ensureTorrentSocket() string {
	if runtime.GOOS != "linux" || a.CoreVersion() != "26.3.27" {
		return ""
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.torrentRecorder != nil {
		return a.torrentRecorder.url
	}
	dir, err := os.MkdirTemp("", "iceslab-bt-")
	if err != nil {
		return ""
	}
	socket := filepath.Join(dir, "events")
	ln, err := net.Listen("unix", socket)
	if err != nil {
		_ = os.Remove(dir)
		return ""
	}
	recorder := &torrentRecorder{dir: dir, url: socket + ":/blocked", samples: make(map[string]dto.TorrentSample)}
	recorder.server = &http.Server{ReadTimeout: 2 * time.Second, WriteTimeout: 2 * time.Second, MaxHeaderBytes: 4096,
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodPost || r.URL.Path != "/blocked" {
				http.NotFound(w, r)
				return
			}
			recorder.mu.Lock()
			active := time.Now().Before(recorder.until)
			recorder.mu.Unlock()
			if !active {
				w.WriteHeader(http.StatusNoContent)
				return
			}
			var event struct {
				Email, Protocol, InboundTag, OutboundTag string
				TS                                       int64
			}
			if json.NewDecoder(http.MaxBytesReader(w, r.Body, 8192)).Decode(&event) != nil {
				w.WriteHeader(400)
				return
			}
			if event.Protocol == "bittorrent" && event.OutboundTag == "blocked" {
				a.mu.Lock()
				id := a.observedUserLocked(event.InboundTag, event.Email)
				a.mu.Unlock()
				if id != "" {
					recorder.add(id, time.Now(), time.Unix(event.TS, 0))
				}
			}
			w.WriteHeader(http.StatusNoContent)
		})}
	a.torrentRecorder = recorder
	go func() { _ = recorder.server.Serve(ln) }()
	return recorder.url
}

// Use only the inbounds in the configuration accepted by the running process.
func (a *Adapter) markTorrentSourceLocked(inbounds []InboundConfig) {
	a.torrentProcess, a.torrentInbounds = nil, nil
	if len(inbounds) == 0 || inbounds[0].torrentWebhook == "" {
		return
	}
	a.torrentProcess = a.proc
	a.torrentInbounds = make(map[string]InboundConfig, len(inbounds))
	for _, in := range inbounds {
		a.torrentInbounds[in.withDefaults().Tag] = in
	}
}

// Raw Xray credentials use per-user email; plain HTTP/SOCKS use the login.
// A login that looks like another user's UUID cannot identify that other user.
func (a *Adapter) observedUserLocked(tag, identity string) string {
	in, ok := a.torrentInbounds[tag]
	if !ok || identity == "" {
		return ""
	}
	if !in.isPlain() {
		if user, present := a.users[identity]; present && user.Email == identity && user.servesOn(in) {
			return identity
		}
		return ""
	}
	found := ""
	for id, user := range a.users {
		if user.Login == identity && user.servesOn(in) {
			if found != "" {
				return ""
			}
			found = id
		}
	}
	return found
}

func (r *torrentRecorder) close() { _ = r.server.Close(); _ = os.Remove(r.dir) }
func (r *torrentRecorder) add(id string, now, at time.Time) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if !now.Before(r.until) || at.After(now) || now.Sub(at) > 5*time.Second {
		return
	}
	key := id + "/" + at.UTC().Format(time.RFC3339)
	b, ok := r.samples[key]
	if !ok {
		if len(r.samples) >= 8192 {
			r.partialUntil = now.Add(3 * time.Minute)
			return
		}
		var salt [16]byte
		if _, err := rand.Read(salt[:]); err != nil {
			r.partialUntil = now.Add(3 * time.Minute)
			return
		}
		b = dto.TorrentSample{ID: hex.EncodeToString(salt[:]), UserID: id}
	}
	b.Count++
	b.At = at.Unix()
	r.samples[key] = b
}
func (a *Adapter) TorrentObservations(recording bool) dto.TorrentObservation {
	a.mu.Lock()
	r, proc, accepted := a.torrentRecorder, a.proc, a.torrentProcess
	a.mu.Unlock()
	out := dto.TorrentObservation{Samples: []dto.TorrentSample{}}
	if r == nil || proc == nil || proc != accepted || !proc.Running() {
		return out
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	now := time.Now()
	out.Reporting = true
	out.Complete = !now.Before(r.partialUntil)
	if !recording {
		r.until = time.Time{}
		clear(r.samples)
		return out
	}
	r.until = now.Add(90 * time.Second)
	for key, b := range r.samples {
		if b.At < now.Add(-3*time.Minute).Unix() {
			delete(r.samples, key)
		} else {
			out.Samples = append(out.Samples, b)
		}
	}
	return out
}
