package steps

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

// agent is one node's synth-agent process: the real agent server with a stand-in
// core (apps/node/cmd/synth-agent), so the panel talks to it over mTLS with the
// payload it issued, as to a VPS.
type agent struct {
	cmd    *exec.Cmd
	events string
	// done closes when the process has exited; exit says how.
	done chan struct{}
	exit error
}

// freePort asks the system for a port nobody holds.
func freePort() (int, error) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 0, fmt.Errorf("free port: %w", err)
	}
	defer func() { _ = l.Close() }()
	addr, ok := l.Addr().(*net.TCPAddr)
	if !ok {
		return 0, errors.New("free port: not a TCP address")
	}
	return addr.Port, nil
}

const portSelectionAttempts = 16

type portPool struct {
	mu   sync.Mutex
	used map[int]struct{}
	next func() (int, error)
}

func newPortPool() *portPool {
	return newPortPoolWithSource(freePort)
}

func newPortPoolWithSource(next func() (int, error)) *portPool {
	return &portPool{used: make(map[int]struct{}), next: next}
}

// reserve remembers every port selected during this Scenario initializer's
// lifetime. The OS probe is intentionally retried before the caller can POST a
// node, because freePort closes its probe listener immediately.
func (p *portPool) reserve() (int, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for attempt := 0; attempt < portSelectionAttempts; attempt++ {
		port, err := p.next()
		if err != nil {
			return 0, fmt.Errorf("select node port: %w", err)
		}
		if port <= 0 || port > 65535 {
			return 0, fmt.Errorf("select node port: OS returned invalid port %d", port)
		}
		if _, exists := p.used[port]; exists {
			continue
		}
		p.used[port] = struct{}{}
		return port, nil
	}
	return 0, fmt.Errorf("select node port: OS repeated an already reserved port %d times", portSelectionAttempts)
}

// startAgent runs the synth-agent for one node. bytesPerPoll is what each user on
// it adds to its counter on every poll of /stats; every user counts as online.
func startAgent(bin, dir, name string, port int, payload string, bytesPerPoll int64) (*agent, error) {
	fleet, err := json.Marshal([]map[string]any{{"name": name, "port": port, "payload": payload}})
	if err != nil {
		return nil, fmt.Errorf("fleet file: %w", err)
	}
	fleetPath := filepath.Join(dir, name+".json")
	if err := os.WriteFile(fleetPath, fleet, 0o600); err != nil {
		return nil, fmt.Errorf("fleet file: %w", err)
	}
	events := filepath.Join(dir, name+".events.ndjson")
	cmd := exec.Command(bin,
		"-nodes", fleetPath,
		"-host", "127.0.0.1",
		"-events", events,
		"-online", "1",
		"-bytes-per-poll", strconv.FormatInt(bytesPerPoll, 10),
	)
	cmd.Env = featureProcessEnv(dir)
	cmd.Stdout, cmd.Stderr = os.Stderr, os.Stderr
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("synth-agent: %w", err)
	}
	a := &agent{cmd: cmd, events: events, done: make(chan struct{})}
	go func() {
		a.exit = cmd.Wait()
		close(a.done)
	}()
	// Up when the port answers; the panel's first poll comes after.
	for range 50 {
		select {
		case <-a.done:
			return nil, fmt.Errorf("synth-agent for %s stopped: %w", name, a.exit)
		default:
		}
		if conn, err := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", port), 200*time.Millisecond); err == nil {
			_ = conn.Close()
			return a, nil
		}
		time.Sleep(100 * time.Millisecond)
	}
	a.stop()
	return nil, fmt.Errorf("synth-agent for %s did not open port %d", name, port)
}

func featureProcessEnv(dir string) []string {
	env := os.Environ()
	for _, key := range []string{"TEMP", "TMP", "TMPDIR"} {
		value := key + "=" + dir
		found := false
		for i, entry := range env {
			name, _, ok := strings.Cut(entry, "=")
			if ok && strings.EqualFold(name, key) {
				env[i], found = value, true
			}
		}
		if !found {
			env = append(env, value)
		}
	}
	return env
}

func (a *agent) stop() {
	if a == nil || a.cmd.Process == nil {
		return
	}
	_ = a.cmd.Process.Kill()
	// Killed on purpose: the exit status says only that, so it is not read.
	<-a.done
}

// coreEvent is one line of the synth-agent's event log: what reached its core.
type coreEvent struct {
	Kind  string `json:"e"`
	User  string `json:"u"`
	Count int    `json:"c"`
}

func (a *agent) eventsSoFar() ([]coreEvent, error) {
	f, err := os.Open(a.events)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("event log: %w", err)
	}
	defer func() { _ = f.Close() }()
	var out []coreEvent
	scan := bufio.NewScanner(f)
	for scan.Scan() {
		var e coreEvent
		if json.Unmarshal(scan.Bytes(), &e) == nil {
			out = append(out, e)
		}
	}
	return out, nil
}

// onCore says whether the user is on the node's core now: the last add or remove
// that reached it for this user.
func (a *agent) onCore(userIDs ...string) (bool, bool, error) {
	events, err := a.eventsSoFar()
	if err != nil {
		return false, false, err
	}
	seen, on := false, false
	for _, e := range events {
		if !matchesAny(e.User, userIDs) {
			continue
		}
		switch e.Kind {
		case "add":
			seen, on = true, true
		case "remove":
			seen, on = true, false
		}
	}
	return seen, on, nil
}

// statsAfterAdd says whether a poll of /stats reached the core after the user was put
// on it, the moment the node has handed over the user's traffic.
func (a *agent) statsAfterAdd(userIDs ...string) (bool, error) {
	events, err := a.eventsSoFar()
	if err != nil {
		return false, err
	}
	added := false
	for _, e := range events {
		switch {
		case e.Kind == "add" && matchesAny(e.User, userIDs):
			added = true
		case e.Kind == "stats" && added && e.Count > 0:
			return true, nil
		}
	}
	return false, nil
}

// A previous poll cannot prove access after reactivation. This scenario
// has a single user on the agent. A later removal invalidates the proof.
func restoredAndPolled(events []coreEvent, ids ...string) bool {
	var admitted, removed, polled bool
	for _, e := range events {
		if e.Kind == "stats" {
			if admitted && removed && e.Count == 1 {
				polled = true
			}
			continue
		}
		if !matchesAny(e.User, ids) {
			continue
		}
		switch e.Kind {
		case "add":
			admitted = true
		case "remove":
			removed = removed || admitted
			admitted, polled = false, false
		}
	}
	return polled
}

// matchesAny: the core knows a user by the id the roster gives it, which carries the
// panel's user id.
func matchesAny(coreUser string, ids []string) bool {
	for _, id := range ids {
		if id != "" && strings.Contains(coreUser, id) {
			return true
		}
	}
	return false
}
