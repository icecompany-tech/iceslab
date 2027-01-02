package awgports

import (
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sync"
	"syscall"
	"time"

	"github.com/google/uuid"
	"golang.org/x/sys/unix"
)

// ReceiptSource has no install, repair or rule mutation path. The controller
// anchor is trusted independently of the agent journal. Configuration cannot
// follow an installation across reboots or network namespaces.
type ReceiptSource struct {
	node, generation, boot uuid.UUID
	ns                     uint64
	root, digest           string
	authority              [3]os.FileInfo
	nft                    os.FileInfo
	// Serialize local readers of the same installation before attempting
	// non-blocking journal locks. A mutating external owner still wins.
	readers [32]chan struct{}
	// Live process only. Never an authority for activation or recovery.
	claims sync.Map // instance UUID -> *installedClaim
}

func receiptDirs(root string) ([3]os.FileInfo, error) {
	var dirs [3]os.FileInfo
	if !filepath.IsAbs(root) || filepath.Clean(root) != root || root == "/" {
		return dirs, ErrInvalidPortCheck
	}
	for i, path := range []string{root, filepath.Join(root, "controller"), filepath.Join(root, "agent")} {
		real, err := filepath.EvalSymlinks(path)
		if err != nil || real != path {
			return dirs, ErrPortCheckUncertain
		}
		st, err := os.Lstat(path)
		if err != nil || st.Mode() != os.ModeDir|0700 || st.Sys().(*syscall.Stat_t).Uid != uint32(os.Geteuid()) {
			return dirs, ErrPortCheckUncertain
		}
		for _, prior := range dirs[:i] {
			if os.SameFile(prior, st) {
				return dirs, ErrPortCheckUncertain
			}
		}
		dirs[i] = st
	}
	return dirs, nil
}

// An open descriptor pins the inode, not its contents. Copy into a
// kernel-sealed descriptor and hash the sealed image itself before use.
func sealedReceiptImage(src *os.File, size int64, digest string) (*os.File, error) {
	if size <= 0 || size > 32<<20 {
		return nil, ErrPortCheckUncertain
	}
	fd, err := unix.MemfdCreate("iceslab-nft", unix.MFD_CLOEXEC|unix.MFD_ALLOW_SEALING)
	if err != nil {
		return nil, ErrPortCheckUncertain
	}
	image := os.NewFile(uintptr(fd), "nft")
	ok := false
	defer func() {
		if !ok {
			_ = image.Close()
		}
	}()
	if n, e := io.Copy(image, io.LimitReader(src, size+1)); e != nil || n != size {
		return nil, ErrPortCheckUncertain
	}
	const seals = unix.F_SEAL_WRITE | unix.F_SEAL_GROW | unix.F_SEAL_SHRINK | unix.F_SEAL_SEAL
	if _, e := unix.FcntlInt(image.Fd(), unix.F_ADD_SEALS, seals); e != nil {
		return nil, ErrPortCheckUncertain
	}
	if got, e := unix.FcntlInt(image.Fd(), unix.F_GET_SEALS, 0); e != nil || got&seals != seals {
		return nil, ErrPortCheckUncertain
	}
	hash := sha256.New()
	if n, e := io.Copy(hash, io.NewSectionReader(image, 0, size)); e != nil || n != size || fmt.Sprintf("%x", hash.Sum(nil)) != digest {
		return nil, ErrPortCheckUncertain
	}
	ok = true
	return image, nil
}

func receiptNFT(digest string, previous os.FileInfo) (*os.File, os.FileInfo, error) {
	const path = "/usr/sbin/nft"
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, nil, ErrPortCheckUncertain
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil || !st.Mode().IsRegular() || st.Mode()&0022 != 0 || st.Mode()&0111 == 0 || (previous != nil && !os.SameFile(st, previous)) {
		return nil, nil, ErrPortCheckUncertain
	}
	var fs unix.Statfs_t
	if unix.Fstatfs(int(f.Fd()), &fs) != nil || fs.Flags&unix.ST_NOEXEC != 0 || unix.Access(path, unix.X_OK) != nil {
		return nil, nil, ErrPortCheckUncertain
	}
	raw, err := os.ReadFile("/proc/self/uid_map")
	var inside, outside, length uint64
	var extra string
	n, _ := fmt.Sscan(string(raw), &inside, &outside, &length, &extra)
	uid := st.Sys().(*syscall.Stat_t).Uid
	// Only the full host map, or the lab's single ID mapping with an
	// unmapped nft owner and host-side root ownership check, are supported.
	if err != nil || n != 3 || inside != 0 || !(outside == 0 && length == 4294967295 && uid == 0 || outside > 0 && length == 1 && uid == 65534) {
		return nil, nil, ErrPortCheckUncertain
	}
	image, err := sealedReceiptImage(f, st.Size(), digest)
	if err != nil {
		return nil, nil, ErrPortCheckUncertain
	}
	return image, st, nil
}

func OpenReceiptSource(root string, node, generation uuid.UUID, digest string) (*ReceiptSource, error) {
	if os.Geteuid() != 0 || node == uuid.Nil || generation == uuid.Nil {
		return nil, ErrInvalidPortCheck
	}
	dirs, err := receiptDirs(root)
	if err != nil {
		return nil, err
	}
	boot, err := dnatBoot()
	if err != nil {
		return nil, err
	}
	ns, err := currentNetworkNamespace()
	if err != nil || ns == 0 {
		return nil, ErrPortCheckUncertain
	}
	f, st, err := receiptNFT(digest, nil)
	if err != nil {
		return nil, err
	}
	// Fail startup if host policy forbids execution of the verified image.
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	probeErr := receiptCommand(ctx, f, "--version").Run()
	if f.Close() != nil || probeErr != nil || ctx.Err() != nil {
		return nil, ErrPortCheckUncertain
	}
	s := &ReceiptSource{node: node, generation: generation, root: root, digest: digest, authority: dirs, nft: st, boot: boot, ns: ns}
	for i := range s.readers {
		s.readers[i] = make(chan struct{}, 1)
	}
	return s, nil
}

func (s *ReceiptSource) current() bool {
	dirs, err := receiptDirs(s.root)
	if err != nil {
		return false
	}
	for i := range dirs {
		if s.authority[i] == nil || !os.SameFile(s.authority[i], dirs[i]) {
			return false
		}
	}
	boot, e := dnatBoot()
	ns, nerr := currentNetworkNamespace()
	return e == nil && nerr == nil && boot == s.boot && ns == s.ns
}

func receiptCommand(ctx context.Context, bin *os.File, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, "/proc/self/fd/3", args...)
	cmd.ExtraFiles = []*os.File{bin}
	cmd.Env = []string{"TZ=UTC", "LC_ALL=C"}
	return cmd
}

func listReceiptTable(ctx context.Context, bin *os.File, table string) ([]byte, error) {
	cmd := receiptCommand(ctx, bin, "-j", "-a", "-n", "list", "table", "ip", table)
	stdout, err := cmd.StdoutPipe()
	if err != nil || cmd.Start() != nil {
		return nil, ErrPortCheckUncertain
	}
	b, err := io.ReadAll(io.LimitReader(stdout, (32<<20)+1))
	if err != nil || len(b) > 32<<20 {
		_ = cmd.Process.Kill()
	}
	if cmd.Wait() != nil || err != nil || ctx.Err() != nil || len(b) > 32<<20 {
		return nil, ErrPortCheckUncertain
	}
	return b, nil
}

func (s *ReceiptSource) acquire(ctx context.Context, installation uuid.UUID) (func(), error) {
	slot := s.readers[int(installation[0])%len(s.readers)]
	if slot == nil {
		return nil, ErrInvalidPortCheck
	}
	select {
	case slot <- struct{}{}:
		return func() { <-slot }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// Read authenticates the whole group before selecting one reservation.
// No HTTP-supplied identity, digest or deadline may replace the root of trust.
func (s *ReceiptSource) Read(ctx context.Context, installation, reservation uuid.UUID) (result CleanupEvidence, err error) {

	err = s.withInstallation(ctx, installation, reservation, func(target CleanupTarget, list receiptList) error {
		rows, err := ReadCleanup(ctx, target, list)
		if err != nil || len(rows) != len(target.Reservations) {
			return ErrPortCheckUncertain
		}
		for i, r := range rows {
			if !r.Valid() || r.Reservation != target.Reservations[i].ID || r.Attempt != rows[0].Attempt || r.Intent != target.Intent {
				return ErrPortCheckUncertain
			}
			if r.Reservation == reservation {
				result = r
			}
		}
		if !result.Valid() {
			return ErrPortCheckUncertain
		}

		return nil
	})
	if err != nil {
		return CleanupEvidence{}, err
	}
	return result, nil
}

type receiptList func(context.Context, string) ([]byte, error)

func (s *ReceiptSource) withInstallation(ctx context.Context, installation, reservation uuid.UUID, inspect func(CleanupTarget, receiptList) error) (err error) {
	return s.withLockedInstallation(ctx, installation, reservation, func(t CleanupTarget, list receiptList, _ func() bool) error { return inspect(t, list) })
}

func (s *ReceiptSource) withLockedInstallation(ctx context.Context, installation, reservation uuid.UUID, inspect func(CleanupTarget, receiptList, func() bool) error) (err error) {
	if s == nil || installation == uuid.Nil || reservation == uuid.Nil || ctx.Err() != nil {
		return ErrInvalidPortCheck
	}
	release, err := s.acquire(ctx, installation)
	if err != nil {
		return err
	}
	defer release()
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	if !s.current() {
		return ErrPortCheckUncertain
	}
	ctrlDir := filepath.Join(s.root, "controller", installation.String())
	agentDir := filepath.Join(s.root, "agent", installation.String())
	ctrl, err := lockDNAT(ctrlDir)
	if err != nil {
		return err
	}
	defer func() {
		if ctrl.Close() != nil {
			err = ErrPortCheckUncertain
		}
	}()
	anchor, err := ctrl.readAnchor()
	a := anchor.Scope
	if err != nil || a.Installation != installation || a.Node != s.node || a.Generation != s.generation || a.Namespace != s.ns || a.Boot != s.boot {
		return ErrPortCheckUncertain
	}
	member := false
	for _, ref := range a.Reservations {
		if ref.Version != 2 {
			return ErrPortCheckUncertain
		}
		member = member || ref.ID == reservation
	}
	if !member {
		return ErrPortCheckUncertain
	}
	control, err := ctrl.Stat()
	if err != nil {
		return ErrPortCheckUncertain
	}
	journal, err := os.Lstat(agentDir)
	if err != nil || !journal.IsDir() || os.SameFile(control, journal) {
		return ErrPortCheckUncertain
	}
	bin, _, err := receiptNFT(s.digest, s.nft)
	if err != nil {
		return err
	}
	defer func() {
		if bin.Close() != nil {
			err = ErrPortCheckUncertain
		}
	}()
	target := CleanupTarget{Directory: agentDir, Installation: installation, Node: s.node, Generation: s.generation, Boot: s.boot, Namespace: s.ns, Reservations: a.Reservations, Intent: anchor.Intent}

	current := func() bool {
		c, cerr := os.Lstat(ctrlDir)
		j, jerr := os.Lstat(agentDir)
		pin, perr := ctrl.lookup(a)
		return cerr == nil && jerr == nil && perr == nil && pin == anchor.Intent && os.SameFile(c, control) && os.SameFile(j, journal) && s.current() && ctx.Err() == nil
	}
	if err = inspect(target, func(ctx context.Context, table string) ([]byte, error) { return listReceiptTable(ctx, bin, table) }, current); err != nil {
		return err
	}
	if !current() {
		return ErrPortCheckUncertain
	}
	return nil
}
