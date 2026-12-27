package server

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"sync/atomic"

	"github.com/icecompany-tech/iceslab/apps/node/internal/atomicfile"
)

// There is one agent serving the node. Its revision tombstones live as long as
// its enrollment, including for removed users. Store no usernames or credentials.
type userRevisionStore struct {
	dir     string
	epoch   string
	process string // immutable for this node-agent lifetime

	initMu sync.Mutex
	ready  bool
	// Once existing core caches have been synchronized, a brand-new user
	// need not restart unrelated healthy engines to establish the baseline.
	syncedEpoch atomic.Value // string
}

type userRevision struct {
	Revision int64  `json:"revision"`
	Digest   string `json:"digest"`
	// Empty between acceptance and successful application. A different process
	// must replay even an applied request to rebuild volatile adapter rosters.
	AppliedBy      string                  `json:"appliedBy,omitempty"`
	AccountingOnly bool                    `json:"accountingOnly,omitempty"`
	PersonalSource *personalSourceRevision `json:"personalSource,omitempty"`
}

type personalSourceRevision struct {
	LeaseID      string `json:"leaseId"`
	LeaseVersion int64  `json:"leaseVersion"`
	ExpiresAt    int64  `json:"expiresAt"`
	Closed       bool   `json:"closed,omitempty"`
	// Empty history means the record predates binding tracking. It cannot
	// authorize a transition to ordinary access.
	Bindings  []string `json:"bindings,omitempty"`
	RevokedAt int64    `json:"revokedAt,omitempty"`
}

const maxPersonalBindingHistory = 128

func (p *personalSourceRevision) valid(revision int64) bool {
	if !canonicalPersonalUUID(p.LeaseID) || p.LeaseVersion <= 0 || p.ExpiresAt <= 0 ||
		p.RevokedAt < 0 || p.RevokedAt > revision || p.RevokedAt != 0 && !p.Closed || len(p.Bindings) > maxPersonalBindingHistory {
		return false
	}
	for i, id := range p.Bindings {
		if !canonicalPersonalUUID(id) || i > 0 && p.Bindings[i-1] >= id {
			return false
		}
	}
	return true
}

func personalBindingHistory(previous *personalSourceRevision, binding string) ([]string, bool) {
	if previous == nil {
		return []string{binding}, true
	}
	if len(previous.Bindings) == 0 || slices.Contains(previous.Bindings, binding) {
		return previous.Bindings, true
	}
	if len(previous.Bindings) == maxPersonalBindingHistory {
		return nil, false
	}
	ids := append(slices.Clone(previous.Bindings), binding)
	slices.Sort(ids)
	return ids, true
}

func (p *personalSourceRevision) permitsOrdinary(ids []string, revision int64) bool {
	if p == nil {
		return true
	}
	if p.RevokedAt <= 0 || revision <= p.RevokedAt || len(p.Bindings) == 0 || len(ids) == 0 {
		return false
	}
	for _, id := range ids {
		if !canonicalPersonalUUID(id) || slices.Contains(p.Bindings, id) {
			return false
		}
	}
	return true
}

func newUserRevisionStore(inboundStore string) *userRevisionStore {
	s := &userRevisionStore{epoch: rand.Text(), process: rand.Text()}
	if inboundStore != "" {
		s.dir = filepath.Join(filepath.Dir(inboundStore), "user-revisions")
	}
	return s
}

// Under pushMu. A grant cannot reuse an earlier receipt after a binding
// moves to a different adapter or its application has been refused.
func (s *userRevisionStore) resetEpoch() { s.epoch = rand.Text() }

func syncRevisionDirectory(path string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	return f.Sync()
}

func (s *userRevisionStore) prepare() error {
	s.initMu.Lock()
	defer s.initMu.Unlock()
	if s.ready {
		return nil
	}
	if s.dir == "" {
		return errors.New("node has no persistent state directory")
	}
	if err := os.Mkdir(s.dir, 0700); err != nil && !errors.Is(err, os.ErrExist) {
		return err
	}
	info, err := os.Lstat(s.dir)
	if err != nil {
		return err
	}
	if !info.IsDir() || info.Mode().Perm()&0077 != 0 {
		return errors.New("unprotected revision directory")
	}
	// A durable file within a newly created directory also needs the directory
	// entry in its parent to be durable.
	if err := syncRevisionDirectory(filepath.Dir(s.dir)); err != nil {
		return err
	}
	s.ready = true
	return nil
}

func (s *userRevisionStore) load(id string) (userRevision, error) {
	var state userRevision
	path := filepath.Join(s.dir, id)
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return state, nil
	}
	if err != nil {
		return state, err
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 || info.Size() > 8192 {
		return state, errors.New("invalid stored revision file")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return state, err
	}
	if err := json.Unmarshal(data, &state); err != nil {
		return state, err
	}
	d, err := hex.DecodeString(state.Digest)
	if err != nil || len(d) != sha256.Size || state.Revision <= 0 {
		return state, errors.New("invalid stored revision")
	}
	if p := state.PersonalSource; p != nil && !p.valid(state.Revision) {
		return state, errors.New("invalid personal source revision")
	}
	return state, nil
}

func (s *userRevisionStore) save(id string, state userRevision) error {
	data, err := json.Marshal(state)
	if err != nil {
		return err
	}
	return atomicfile.Write(filepath.Join(s.dir, id), data, 0600)
}

func (s *userRevisionStore) lock(id string) (func(), error) {
	key := sha256.Sum256([]byte(id))
	return lockRevisionFile(filepath.Join(s.dir, "lock-"+hex.EncodeToString(key[:1])))
}
