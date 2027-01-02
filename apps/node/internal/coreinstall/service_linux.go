//go:build linux

package coreinstall

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/icecompany-tech/iceslab/apps/node/internal/atomicfile"
	"github.com/icecompany-tech/iceslab/apps/node/internal/core"
	"github.com/icecompany-tech/iceslab/apps/node/internal/payload"
)

const maxRecords = 512

type record struct {
	Result
	Digest string    `json:"digest"`
	At     time.Time `json:"at"`
}

type service struct {
	id    Identity
	dir   string
	ctx   context.Context
	mu    sync.Mutex
	busy  bool
	fault bool
	web   webCache
	jobs  map[string]record
}

// Enroll is called only by the local root installer with a freshly supplied
// payload. Only the public identity and pin survive here, never the mTLS key.
func Enroll(in io.Reader) error {
	if os.Geteuid() != 0 || !owned(Policy, true) {
		return errors.New("root-owned installer policy directory required")
	}
	raw, err := io.ReadAll(io.LimitReader(in, 1<<20))
	if err != nil {
		return err
	}
	p, err := payload.Decode(strings.TrimSpace(string(raw)))
	if err != nil {
		return errors.New("invalid enrollment")
	}
	id := Identity{NodeID: p.NodeID, Fingerprint: p.PanelClientFingerprint}
	if id.NodeID == "" || id.Fingerprint == "" {
		return ErrLegacyEnrollment
	}
	if !id.valid() {
		return errors.New("malformed enrollment identity")
	}
	data, err := json.Marshal(id)
	if err != nil {
		return err
	}
	return atomicfile.Write(Policy+"/enrollment.json", data, 0600)
}

func (s *service) save(rec record) error {
	if err := s.writeJournalRecord(rec); err != nil {
		return err
	}
	s.jobs[rec.ID] = rec
	return nil
}

func (s *service) writeJournalRecord(rec record) error {
	if !rec.valid() {
		return errInvalidJournalRecord
	}
	data, err := json.Marshal(rec)
	if err != nil {
		return err
	}
	return atomicfile.Write(filepath.Join(s.dir, rec.ID+".json"), data, 0600)
}

func (s *service) prune(jobs map[string]record, now time.Time) error {
	for id, rec := range jobs {
		if rec.Status != "running" && rec.At.Before(now.Add(-24*time.Hour)) {
			if err := os.Remove(filepath.Join(s.dir, id+".json")); err != nil {
				return err
			}
			delete(jobs, id)
		}
	}
	return nil
}

func (s *service) recover() error {
	entries, err := os.ReadDir(s.dir)
	if err != nil {
		return err
	}
	jobs := make(map[string]record)
	var interrupted []string
	for _, entry := range entries {
		name := entry.Name()
		if !strings.HasSuffix(name, ".json") {
			continue
		}
		id := strings.TrimSuffix(name, ".json")
		if !UUID.MatchString(id) {
			return errors.New("invalid installation journal")
		}
		rec, err := readJournalRecord(filepath.Join(s.dir, name), id)
		if err != nil {
			return err
		}
		jobs[id] = rec
		if rec.Status == "running" || rec.Status == "queued" {
			interrupted = append(interrupted, id)
		}
	}

	// Validate the entire journal before changing any record, pruning it,
	// or making it visible through GET.
	now := time.Now().UTC()
	for _, id := range interrupted {
		rec := jobs[id]
		// The script may have committed a package transaction before a
		// machine restart. Never execute it again without a new operator action.
		rec.Status = "interrupted"
		rec.Code = "INSTALL_INTERRUPTED"
		rec.At = now
		if err := s.writeJournalRecord(rec); err != nil {
			return err
		}
		jobs[id] = rec
	}
	if err := s.prune(jobs, now); err != nil {
		return err
	}
	s.jobs = jobs
	return nil
}

func sendResult(w http.ResponseWriter, rec record) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(rec.Result)
}

func (s *service) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method == "GET" && r.URL.Path == "/enrolled/"+s.id.NodeID {
		s.mu.Lock()
		fault := s.fault
		s.mu.Unlock()
		if fault {
			failure(w, 503, "INSTALLER_UNAVAILABLE")
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(struct {
			Version    int    `json:"version"`
			WebVersion string `json:"webVersion,omitempty"`
		}{1, s.webVersion()})
		return
	}
	key := OperationID(r.URL.Path)
	if key == "" || r.Header.Get("X-Iceslab-Node") != s.id.NodeID {
		failure(w, 404, "NOT_FOUND")
		return
	}
	switch r.Method {
	case "GET":
		s.mu.Lock()
		rec, ok := s.jobs[key]
		fault := s.fault
		s.mu.Unlock()
		if fault {
			failure(w, 503, "INSTALLER_UNAVAILABLE")
			return
		}
		if !ok {
			failure(w, 404, "INSTALL_NOT_FOUND")
			return
		}
		sendResult(w, rec)
	case "PUT":
		s.submit(w, r, key)
	default:
		failure(w, 405, "METHOD_NOT_ALLOWED")
	}
}

func (s *service) submit(w http.ResponseWriter, r *http.Request, key string) {
	data, err := io.ReadAll(http.MaxBytesReader(w, r.Body, Limit))
	var env Envelope
	if err != nil || strict(data, &env) != nil {
		failure(w, 400, "INVALID_TICKET")
		return
	}
	now := time.Now().UTC()
	t, digest, code := s.id.verify(key, env, now)
	if code != "" {
		failure(w, 403, code)
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.fault {
		failure(w, 503, "INSTALLER_UNAVAILABLE")
		return
	}
	if previous, ok := s.jobs[key]; ok {
		if previous.Digest != digest {
			failure(w, 409, "INSTALL_ID_CONFLICT")
			return
		}
		sendResult(w, previous)
		return
	}
	if !now.Before(t.ExpiresAt) {
		failure(w, 410, "INSTALL_TICKET_EXPIRED")
		return
	}
	if s.busy {
		failure(w, 409, "NODE_INSTALL_BUSY")
		return
	}
	sel, vars, ok := t.selection(core.MachineArch())
	if !ok {
		failure(w, 400, "INVALID_SELECTION")
		return
	}
	// Publisher verification can need a GitHub request. Do it in the
	// independent worker, without holding a live panel/agent HTTP connection.
	var assetURL string
	if sel.Recipe == nil {
		assetURL = t.CoreVersions[engines[t.Engine].Name].Assets[t.Arch].URL
	}
	if err := s.prune(s.jobs, now); err != nil || len(s.jobs) >= maxRecords {
		failure(w, 503, "INSTALLER_UNAVAILABLE")
		return
	}
	if !time.Now().Before(t.ExpiresAt) {
		failure(w, 410, "INSTALL_TICKET_EXPIRED")
		return
	}
	rec := record{Result: Result{ID: key, Engine: t.Engine, Status: "running"}, Digest: digest, At: now}
	if err := s.save(rec); err != nil {
		failure(w, 503, "INSTALLER_UNAVAILABLE")
		return
	}
	s.busy = true
	go func() {
		version, tools, code := execute(s.ctx, sel, vars, assetURL, t.ExpiresAt)
		s.mu.Lock()
		defer s.mu.Unlock()
		// Start with the durable record; the HTTP handler may still be
		// encoding its own immutable copy for the panel.
		final := s.jobs[key]
		final.At = time.Now().UTC()
		final.Status = "succeeded"
		final.Version = version
		final.ToolsVersion = tools
		if code != "" {
			final.Status = "failed"
			final.Code = code
		}
		if s.save(final) != nil {
			s.fault = true
		}
		s.busy = false
	}()
	sendResult(w, rec)
}

// Run serves only an AF_UNIX socket inside a root-owned directory. The main
// agent's mTLS listener is the sole network entry point. This service and its
// journal survive restarts of the main agent during an install.
func Run(ctx context.Context) error {
	if os.Geteuid() != 0 {
		return errors.New("the local installation service requires root")
	}
	for _, dir := range []string{Policy, Scripts, Scripts + "/lib", State, State + "/home"} {
		if !owned(dir, true) {
			return errors.New("installation directory permissions are invalid")
		}
	}
	idData, err := fileBytes(Policy+"/enrollment.json", 4096)
	if err != nil {
		return err
	}
	var id Identity
	if strict(idData, &id) != nil || !id.valid() {
		return errors.New("missing trusted enrollment")
	}
	lock, err := os.OpenFile(State+"/service.lock", os.O_CREATE|os.O_RDWR|syscall.O_NOFOLLOW, 0600)
	if err != nil {
		return err
	}
	defer lock.Close()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return errors.New("installation service already active")
	}
	dir := filepath.Join(State, id.NodeID)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	if !owned(dir, true) {
		return errors.New("installation journal permissions are invalid")
	}
	s := &service{id: id, dir: dir, ctx: ctx, jobs: make(map[string]record)}
	if err := s.recover(); err != nil {
		return err
	}
	if info, err := os.Lstat(Socket); err == nil {
		if info.Mode()&os.ModeSocket == 0 {
			return errors.New("invalid control socket path")
		}
		if err := os.Remove(Socket); err != nil {
			return err
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	l, err := net.Listen("unix", Socket)
	if err != nil {
		return err
	}
	defer l.Close()
	if group, err := user.LookupGroup("iceslab-node"); err == nil {
		gid, err := strconv.Atoi(group.Gid)
		if err != nil {
			return err
		}
		if err := os.Chown(Socket, 0, gid); err != nil {
			return err
		}
	}
	if err := os.Chmod(Socket, 0660); err != nil {
		return err
	}
	srv := http.Server{Handler: s, ReadTimeout: 5 * time.Second, WriteTimeout: 20 * time.Second, IdleTimeout: 10 * time.Second, MaxHeaderBytes: 8192}
	go func() { <-ctx.Done(); _ = srv.Close() }()
	err = srv.Serve(l)
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}
