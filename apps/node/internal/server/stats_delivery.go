package server

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"runtime"
	"strings"
	"sync"

	"github.com/icecompany-tech/iceslab/apps/node/internal/atomicfile"
	"github.com/icecompany-tech/iceslab/apps/node/internal/dto"
)

const statsBudget = 64 << 20

// Only the authenticated panel can advance a destructive read. The previous
// committed observation is the retry key; a replacement lease is not an ACK.
type statsDelivery struct {
	mu        sync.Mutex
	loaded    bool
	pending   *statsBatch
	dirty     bool
	confirmed string
}

type statsBatch struct {
	Node   string
	After  string
	ID     string
	Body   json.RawMessage
	Digest string
}

func statsID(value string) bool {
	if len(value) != 32 || value == "00000000000000000000000000000000" || value != strings.ToLower(value) {
		return false
	}
	_, err := hex.DecodeString(value)
	return err == nil
}

func (b *statsBatch) digest() string {
	h := sha256.New()
	io.WriteString(h, b.Node+"\x00"+b.After+"\x00"+b.ID+"\x00")
	h.Write(b.Body)
	return hex.EncodeToString(h.Sum(nil))
}

func (d *statsDelivery) load(path, node string) error {
	if d.loaded || path == "" {
		return nil
	}
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		d.loaded = true
		return nil
	}
	if err != nil {
		return err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, statsBudget+4096))
	if err != nil {
		return err
	}
	var b statsBatch
	if len(data) >= statsBudget+4096 || json.Unmarshal(data, &b) != nil || b.Node != node ||
		(!statsID(b.After) && b.After != "initial") || !statsID(b.ID) || b.ID == b.After ||
		len(b.Body) == 0 || len(b.Body) > statsBudget || b.Digest != b.digest() {
		return errors.New("invalid statistics journal")
	}
	if string(b.Body) == "null" {
		d.confirmed = b.ID
	} else {
		d.pending = &b
	}
	d.loaded = true
	return nil
}

// Start journaling on the first destructive observation. Nodes with only
// cumulative counters already have a durable panel baseline.
func requiresStatsJournal(s dto.GetStatsResponse) bool {
	for _, u := range s.Users {
		if !u.Cumulative && (u.BytesIn > 0 || u.BytesOut > 0) {
			return true
		}
	}
	for _, c := range s.Cores {
		// Fence the first empty or unavailable interval as well. Otherwise
		// a delayed initial GET can drain the next interval after a new lease.
		if c.Engine == "hysteria" || c.Engine == "shadowsocks" || (c.Protocol == "shadowsocks" && c.Engine == "xray") || c.Engine == "amneziawg" {
			return true
		}
		if !c.Cumulative && !c.NoData && !(c.Protocol == "mtproto" && c.Engine == "mtproto") && (c.BytesIn > 0 || c.BytesOut > 0) {
			return true
		}
	}
	return len(s.Cores) == 0 && !s.Cumulative && (s.TotalBytesIn > 0 || s.TotalBytesOut > 0)
}

func (s *Server) statsPath() string {
	// The Linux journal requires fsync of the parent directory. A server
	// without persistent storage uses the old unacknowledged protocol.
	if runtime.GOOS != "linux" || s.cfg.InboundsStorePath == "" {
		return ""
	}
	return s.cfg.InboundsStorePath + ".stats-pending"
}

func (d *statsDelivery) clear(path string) error {
	// Replace the payload with a small durable receipt. Removing the journal
	// would let a delayed initial GET take another sample after restart.
	receipt := *d.pending
	receipt.Body = json.RawMessage("null")
	receipt.Digest = receipt.digest()
	data, err := json.Marshal(receipt)
	if err != nil {
		return err
	}
	if err := atomicfile.Write(path, data, 0600); err != nil {
		return err
	}
	d.confirmed = d.pending.ID
	d.pending = nil
	d.dirty = false
	return nil
}

// Confirming immediately after commit leaves no outstanding read during an
// orderly rollback. A lost POST is also acknowledged by the next GET.
func (s *Server) confirmStats(w http.ResponseWriter, r *http.Request) {
	values := r.Header.Values("X-Iceslab-Stats-Ack")
	if len(values) != 1 || !statsID(values[0]) {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	d := &s.stats
	d.mu.Lock()
	defer d.mu.Unlock()
	path := s.statsPath()
	if path == "" {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	if err := d.load(path, s.cfg.Payload.NodeID); err != nil {
		w.WriteHeader(http.StatusServiceUnavailable)
		return
	}
	if d.pending == nil && d.confirmed != "" && d.confirmed != values[0] {
		w.WriteHeader(http.StatusConflict)
		return
	}
	if d.pending != nil {
		if d.pending.ID != values[0] || d.dirty {
			w.WriteHeader(http.StatusConflict)
			return
		}
		if err := d.clear(path); err != nil {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) statsResponse(r *http.Request, ack string) (*statsBatch, int) {
	d := &s.stats
	d.mu.Lock()
	defer d.mu.Unlock()
	if r.Context().Err() != nil {
		return nil, http.StatusServiceUnavailable
	}
	path := s.statsPath()
	node := s.cfg.Payload.NodeID
	if err := d.load(path, node); err != nil {
		return nil, http.StatusServiceUnavailable
	}
	if path == "" || ack == "" {
		// Never let an old or diagnostic client drain another interval while
		// the panel is recovering the previous one.
		if d.pending != nil || d.confirmed != "" {
			return nil, http.StatusConflict
		}
		body, err := json.Marshal(s.collectStats())
		if err != nil {
			return nil, http.StatusInternalServerError
		}
		return &statsBatch{Body: body}, http.StatusOK
	}
	if d.pending == nil && d.confirmed != "" && d.confirmed != ack {
		return nil, http.StatusConflict
	}
	if b := d.pending; b != nil {
		switch ack {
		case b.After: // A transport or database failure. Replay below.
		case b.ID:
			if d.dirty || d.clear(path) != nil {
				return nil, http.StatusServiceUnavailable
			}
		default:
			return nil, http.StatusConflict
		}
	}
	if d.pending == nil {
		// Generate and validate the ID before any reset-on-read calls.
		var nonce [16]byte
		if _, err := rand.Read(nonce[:]); err != nil {
			return nil, http.StatusServiceUnavailable
		}
		id := hex.EncodeToString(nonce[:])
		if !statsID(id) || id == ack {
			return nil, http.StatusServiceUnavailable
		}
		sample := s.collectStats()
		body, err := json.Marshal(sample)
		if err != nil || len(body) > statsBudget {
			return nil, http.StatusInternalServerError
		}
		b := &statsBatch{Node: node, After: ack, Body: body}
		// Once a journal is active, even an empty interval must advance its
		// receipt together with the database cursor.
		if d.confirmed == "" && !requiresStatsJournal(sample) {
			return b, http.StatusOK
		}
		b.ID = id
		b.Digest = b.digest()
		d.pending = b
		d.dirty = true
	}
	if d.dirty {
		// Retain the batch in memory on storage failure. Do not touch the
		// adapters again until it is durable and the panel confirms it.
		data, err := json.Marshal(d.pending)
		if err != nil || atomicfile.Write(path, data, 0600) != nil {
			return nil, http.StatusServiceUnavailable
		}
		d.dirty = false
	}
	return d.pending, http.StatusOK
}

func (s *Server) serveStats(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	ack := r.Header.Get("X-Iceslab-Stats-Ack")
	if values := r.Header.Values("X-Iceslab-Stats-Ack"); len(values) > 1 || (len(values) == 1 && ack != "initial" && !statsID(ack)) {
		writeError(w, http.StatusBadRequest, "INVALID_STATS_ACK", "Invalid statistics acknowledgement")
		return
	}
	batch, status := s.statsResponse(r, ack)
	if status != http.StatusOK {
		writeError(w, status, "STATS_PENDING", "Statistics delivery unavailable")
		return
	}
	if batch.ID != "" {
		w.Header().Set("X-Iceslab-Stats-Delivery", "journal-v1")
		w.Header().Set("X-Iceslab-Stats-Id", batch.ID)
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(batch.Body)
}
