package nativegre

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"syscall"

	"github.com/google/uuid"
)

const (
	journalFile               = "state.v1"
	maxJournalBytes           = 8 << 20
	maxJournalRecords         = 4096
	journalGrowthReserve      = 64 + 96 // maximum ProbeSHA growth and JSON witness
	journalRouteACKReserve    = 2*maxRouteReceiptBytes + len(`,"RouteACK":""`)
	journalRouteIntentReserve = 2*maxRouteReceiptBytes + len(`,"RouteIntent":""`)
)

var (
	ErrJournalUnavailable = errors.New("native GRE journal unavailable")
	ErrJournalBusy        = errors.New("native GRE journal already in use")
	ErrJournalCapacity    = errors.New("native GRE journal capacity exceeded")
)

// JournalIdentity is provisioned independently of the state file. StoreID
// identifies one history and must never be reused to initialize another.
// Namespace is the backend's stable, pinned namespace identity.
type JournalIdentity struct {
	StoreID   uuid.UUID
	NodeID    uuid.UUID
	Namespace uint64
}

func (id JournalIdentity) valid() bool {
	return id.StoreID != uuid.Nil && id.NodeID != uuid.Nil && id.Namespace != 0
}

func (id JournalIdentity) contains(slot Slot) bool {
	return slot.NodeID == id.NodeID && slot.Namespace == id.Namespace && slot.LinkID != uuid.Nil
}

type journalSnapshot struct {
	Version  int
	Identity JournalIdentity
	Records  []Record
}

// fileJournal holds an exclusive flock on the private directory for the
// runtime's lifetime. A single bounded snapshot covers all slots, including
// tombstones. Missing snapshot data can never be read as an empty slot.
type fileJournal struct {
	path   string
	id     JournalIdentity
	dir    *os.File
	root   *os.Root
	gate   chan struct{}
	head   [sha256.Size]byte
	failed bool
	closed bool
	onLoss func() error
}

// InitializeFileJournal is for explicit provisioning of a new history in an
// absent directory under a trusted parent. It never repairs or overwrites a
// previous journal. The caller must independently establish virgin state.
func InitializeFileJournal(path string, id JournalIdentity) error {
	if !id.valid() || !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return ErrJournalUnavailable
	}
	if err := os.Mkdir(path, 0o700); err != nil {
		return journalError(err)
	}
	j, err := lockFileJournal(path, id)
	if err != nil {
		return err
	}
	defer j.release()
	// A competing open may have acquired the lock before us. Never replace
	// an existing snapshot, even in an explicitly created directory.
	if _, err := j.root.Lstat(journalFile); !errors.Is(err, os.ErrNotExist) {
		return ErrJournalUnavailable
	}
	if err := j.write(journalSnapshot{Version: 1, Identity: id, Records: []Record{}}, 0); err != nil {
		return err
	}
	parent, err := os.Open(filepath.Dir(path))
	if err != nil {
		return journalError(err)
	}
	syncErr := parent.Sync()
	return journalError(errors.Join(syncErr, parent.Close()))
}

func lockFileJournal(path string, id JournalIdentity) (*fileJournal, error) {
	if !id.valid() || !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return nil, ErrJournalUnavailable
	}
	fd, err := syscall.Open(path, syscall.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0)
	if err != nil {
		return nil, journalError(err)
	}
	dir := os.NewFile(uintptr(fd), path)
	fail := func(err error) (*fileJournal, error) {
		_ = dir.Close()
		return nil, err
	}
	info, err := dir.Stat()
	if err != nil || !privateJournalMode(info, os.ModeDir|0o700) {
		return fail(ErrJournalUnavailable)
	}
	if err := syscall.Flock(fd, syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return fail(ErrJournalBusy)
		}
		return fail(journalError(err))
	}
	root, err := os.OpenRoot(path)
	if err != nil {
		return fail(journalError(err))
	}
	rootInfo, err := root.Stat(".")
	if err != nil || !os.SameFile(info, rootInfo) {
		_ = root.Close()
		return fail(ErrJournalUnavailable)
	}
	return &fileJournal{path: path, id: id, dir: dir, root: root, gate: make(chan struct{}, 1)}, nil
}

func privateJournalMode(info os.FileInfo, want os.FileMode) bool {
	if info == nil || info.Mode() != want {
		return false
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	return ok && stat.Uid == uint32(os.Geteuid()) && (want.IsDir() || stat.Nlink == 1)
}

func journalError(err error) error {
	if err == nil {
		return nil
	}
	return fmt.Errorf("%w: %w", ErrJournalUnavailable, err)
}

func (j *fileJournal) release() {
	_ = j.root.Close()
	_ = j.dir.Close()
}

func (j *fileJournal) markFailed(err error) error {
	if !j.failed {
		j.failed = true
		if j.onLoss != nil {
			return errors.Join(err, j.onLoss())
		}
	}
	return err
}

func (j *fileJournal) take(ctx context.Context) (func(), error) {
	select {
	case j.gate <- struct{}{}:
		return func() { <-j.gate }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (j *fileJournal) Lock(ctx context.Context, slot Slot) (func(), error) {
	unlock, err := j.take(ctx)
	if err != nil {
		return nil, err
	}
	if j.closed || j.failed || !j.id.contains(slot) {
		unlock()
		return nil, ErrJournalUnavailable
	}
	return unlock, nil
}

func (j *fileJournal) pinned() bool {
	dir, err := j.dir.Stat()
	if err != nil || !privateJournalMode(dir, os.ModeDir|0o700) {
		return false
	}
	current, err := os.Lstat(j.path)
	return err == nil && os.SameFile(dir, current)
}

func journalPosition(records []Record, link uuid.UUID) (int, bool) {
	return slices.BinarySearchFunc(records, link, func(r Record, link uuid.UUID) int {
		return bytes.Compare(r.Owner.LinkID[:], link[:])
	})
}

func (j *fileJournal) Load(ctx context.Context, slot Slot) (Record, error) {
	if err := ctx.Err(); err != nil {
		return Record{}, err
	}
	if !j.id.contains(slot) {
		return Record{}, ErrJournalUnavailable
	}
	snap, err := j.read()
	if err != nil {
		return Record{}, err
	}
	if i, ok := journalPosition(snap.Records, slot.LinkID); ok {
		return snap.Records[i], nil
	}
	return Record{}, nil
}

func (j *fileJournal) Store(ctx context.Context, slot Slot, record Record) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if !j.id.contains(slot) || !validJournalRecord(slot, record) {
		return ErrJournalUnavailable
	}
	snap, err := j.read()
	if err != nil {
		return err
	}
	index, exists := journalPosition(snap.Records, slot.LinkID)
	var prior Record
	if exists {
		prior = snap.Records[index]
	}
	if !journalTransition(prior, record) {
		return ErrNativeGREConflict
	}
	if exists {
		snap.Records[index] = record
	} else {
		if len(snap.Records) >= maxJournalRecords {
			return ErrJournalUnavailable
		}
		snap.Records = slices.Insert(snap.Records, index, record)
	}
	reserve := journalReserveForStore(exists, prior, record, snap)
	return j.write(snap, reserve)
}

func journalReserveForStore(exists bool, prior, next Record, snap journalSnapshot) int {
	if !exists || prior.Phase == Closed && next.Owner.Revision > prior.Owner.Revision {
		return journalGrowthReserve*journalLiveRecordCount(snap) +
			journalRouteReceiptReserve(snap)
	}
	return 0
}

func journalLiveRecordCount(snap journalSnapshot) int {
	count := 0
	for _, record := range snap.Records {
		if record.Phase != Closed {
			count++
		}
	}
	return count
}

func journalRouteReceiptReserve(snap journalSnapshot) int {
	reserve := 0
	for _, record := range snap.Records {
		if record.Phase == Preparing && record.Projection != "" {
			if record.RouteIntent == "" {
				reserve += journalRouteIntentReserve
			}
			if record.RouteACK == "" {
				reserve += journalRouteACKReserve
			}
		}
	}
	return reserve
}

func validJournalRecord(slot Slot, r Record) bool {
	if !validRecord(slot, r) {
		return false
	}
	var plan NetlinkPlan
	if r.Projection != "" {
		var err error
		plan, err = r.decodeProjection()
		if r.Phase == Closed || err != nil || validateLinuxProjection(plan) != nil {
			return false
		}
	}
	if r.RouteACK != "" {
		if r.Phase == Preparing || r.Phase == Closed || r.Projection == "" || len(r.RouteACK) > 2048 {
			return false
		}
		for i := 0; i < len(r.RouteACK); i++ {
			if r.RouteACK[i] > 0x7f {
				return false
			}
		}
		if err := validateRouteReceipt(plan, r.RouteACK); err != nil {
			return false
		}
	}
	if r.RouteIntent != "" {
		if r.Phase == Closed || r.Projection == "" || len(r.RouteIntent) > 2048 {
			return false
		}
		for i := 0; i < len(r.RouteIntent); i++ {
			if r.RouteIntent[i] > 0x7f {
				return false
			}
		}
		if err := validateRouteReceipt(plan, r.RouteIntent); err != nil {
			return false
		}
		if (r.Phase == Prepared || r.Phase == Opening || r.Phase == Active) && r.RouteACK != r.RouteIntent {
			return false
		}
		if r.Phase == Closing && r.RouteACK != "" && r.RouteACK != r.RouteIntent {
			return false
		}
	}
	// Rows written before witnesses were introduced remain readable
	// for recovery only. Activation separately requires a valid witness.
	if r.ProbeFence != (ProbeWitness{}) && (!r.ProbeFence.valid() || r.ProbeSHA == ([32]byte{})) {
		return false
	}
	switch r.Phase {
	case Preparing, Closing, Closed:
		return r.ProbeSHA == [32]byte{}
	case Opening, Active:
		return r.ProbeSHA != [32]byte{}
	default:
		return true
	}
}

func journalTransition(prior, next Record) bool {
	if prior.Phase == 0 || next.Owner.Revision > prior.Owner.Revision && prior.Phase == Closed {
		return (next.Phase == Preparing || next.Phase == Closed) && next.RouteACK == "" && next.RouteIntent == ""
	}
	if next.Phase == Closed && (next.Projection != "" || next.RouteACK != "" || next.RouteIntent != "") ||
		next.Phase != Closed && prior.Projection != next.Projection ||
		next.Phase != Closed && prior.RouteACK != "" && next.RouteACK != prior.RouteACK ||
		next.Phase != Closed && prior.RouteIntent != "" && next.RouteIntent != prior.RouteIntent ||
		prior.RouteIntent == "" && next.RouteIntent != "" &&
			(prior.Phase != Preparing || next.Phase != Preparing || prior.RouteACK != "" || next.RouteACK != "" || prior.ProbeSHA != next.ProbeSHA) ||
		prior.RouteACK == "" && next.RouteACK != "" &&
			(prior.Phase != Preparing || next.Phase != Prepared) {
		return false
	}
	if next.RouteIntent != "" && (next.Phase == Prepared || next.Phase == Opening || next.Phase == Active) && next.RouteACK != next.RouteIntent {
		return false
	}
	if prior.Owner != next.Owner || !prior.ValidUntil.Equal(next.ValidUntil) {
		return false
	}
	if next.Phase != Closing && next.Phase != Closed && prior.ProbeFence != next.ProbeFence {
		if prior.Phase != Prepared || next.Phase != Prepared || prior.ProbeFence.valid() && next.ProbeFence.valid() {
			return false
		}
	}
	switch prior.Phase {
	case Preparing:
		if next.Phase == Preparing {
			return prior.RouteIntent == "" && next.RouteIntent != ""
		}
		return next.Phase == Prepared || next.Phase == Closing
	case Prepared:
		return next.Phase == Prepared || next.Phase == Opening && prior.ProbeSHA == next.ProbeSHA || next.Phase == Closing
	case Opening:
		return next.Phase == Active && prior.ProbeSHA == next.ProbeSHA || next.Phase == Closing
	case Active:
		return next.Phase == Closing
	case Closing:
		return next.Phase == Closing || next.Phase == Closed
	default:
		return false
	}
}

func (j *fileJournal) read() (snap journalSnapshot, result error) {
	defer func() {
		if result != nil {
			result = j.markFailed(result)
		}
	}()
	return j.readValidated()
}

// readValidated checks the same disk image for both operational and
// diagnostic reads. Only operational reads may initialize the trusted head
// or invoke recovery on loss. The caller holds the journal gate.
func (j *fileJournal) readValidated() (snap journalSnapshot, result error) {
	if j.failed || j.closed || !j.pinned() {
		return snap, ErrJournalUnavailable
	}
	f, err := j.root.OpenFile(journalFile, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return snap, journalError(err)
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil || !privateJournalMode(info, 0o600) || info.Size() <= sha256.Size || info.Size() > maxJournalBytes {
		return snap, ErrJournalUnavailable
	}
	data, err := io.ReadAll(io.LimitReader(f, maxJournalBytes+1))
	if err != nil || int64(len(data)) != info.Size() {
		return snap, ErrJournalUnavailable
	}
	body := data[sha256.Size:]
	sum := sha256.Sum256(body)
	if !bytes.Equal(data[:sha256.Size], sum[:]) || j.head != [sha256.Size]byte{} && sum != j.head ||
		json.Unmarshal(body, &snap) != nil || snap.Version != 1 || snap.Identity != j.id ||
		snap.Records == nil || len(snap.Records) > maxJournalRecords {
		return journalSnapshot{}, ErrJournalUnavailable
	}
	canonical, err := json.Marshal(snap)
	if err != nil || !bytes.Equal(canonical, body) {
		return journalSnapshot{}, ErrJournalUnavailable
	}
	for i, r := range snap.Records {
		if !j.id.contains(r.Owner.Slot) || !validJournalRecord(r.Owner.Slot, r) ||
			i > 0 && bytes.Compare(snap.Records[i-1].Owner.LinkID[:], r.Owner.LinkID[:]) >= 0 {
			return journalSnapshot{}, ErrJournalUnavailable
		}
	}
	if j.head == [sha256.Size]byte{} {
		j.head = sum
	}
	return snap, nil
}

func (j *fileJournal) write(snap journalSnapshot, reserve int) (result error) {
	defer func() {
		if result != nil && !errors.Is(result, ErrJournalCapacity) {
			result = j.markFailed(result)
		}
	}()
	if j.failed || j.closed || !j.pinned() {
		return ErrJournalUnavailable
	}
	body, err := json.Marshal(snap)
	if err != nil {
		return ErrJournalUnavailable
	}
	if reserve < 0 || len(body) > maxJournalBytes-sha256.Size ||
		reserve > maxJournalBytes-sha256.Size-len(body) {
		return ErrJournalCapacity
	}
	tempID, err := uuid.NewRandom()
	if err != nil {
		return journalError(err)
	}
	temp := ".pending-" + tempID.String()
	f, err := j.root.OpenFile(temp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return journalError(err)
	}
	defer func() { _ = j.root.Remove(temp) }()
	sum := sha256.Sum256(body)
	_, writeErr := f.Write(append(sum[:], body...))
	syncErr := f.Sync()
	closeErr := f.Close()
	if err := errors.Join(writeErr, syncErr, closeErr); err != nil {
		return journalError(err)
	}
	if err := j.root.Rename(temp, journalFile); err != nil {
		return journalError(err)
	}
	if err := j.dir.Sync(); err != nil {
		return journalError(err)
	}
	if !j.pinned() {
		return ErrJournalUnavailable
	}
	j.head = sum
	return nil
}
