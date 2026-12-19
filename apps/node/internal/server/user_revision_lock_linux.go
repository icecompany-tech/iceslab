//go:build linux

package server

import (
	"errors"
	"os"
	"syscall"
)

// Separate open-file descriptions conflict even within the same agent. The
// stable stripe files also cover in-flight requests during process replacement.
// Never unlink a lock file; that would let a new caller lock a different inode.
func lockRevisionFile(path string) (func(), error) {
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE|syscall.O_NOFOLLOW, 0600)
	if err != nil {
		return nil, err
	}
	st, err := f.Stat()
	if err != nil || !st.Mode().IsRegular() || st.Mode().Perm()&0077 != 0 {
		f.Close()
		return nil, errors.New("invalid node revision lock")
	}
	for {
		err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX)
		if !errors.Is(err, syscall.EINTR) {
			break
		}
	}
	if err != nil {
		f.Close()
		return nil, err
	}
	return func() { _ = f.Close() }, nil
}
