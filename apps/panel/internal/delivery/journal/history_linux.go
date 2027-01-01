//go:build linux

package journal

import (
	"os"
	"path/filepath"
	"syscall"
)

func lockHistory(path string) (*os.Root, *os.File, error) {
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil || !filepath.IsAbs(path) || resolved != path || path == "/" {
		return nil, nil, errHistory
	}
	root, err := os.OpenRoot(path)
	if err != nil {
		return nil, nil, errHistory
	}
	dir, err := root.Open(".")
	if err != nil {
		root.Close()
		return nil, nil, errHistory
	}
	info, err := dir.Stat()
	if err == nil && info.Mode() == os.ModeDir|0700 && info.Sys().(*syscall.Stat_t).Uid == uint32(os.Geteuid()) &&
		syscall.Flock(int(dir.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) == nil && dir.Sync() == nil {
		return root, dir, nil
	}
	dir.Close()
	root.Close()
	return nil, nil, errHistory
}

func privateHistoryFile(info os.FileInfo) bool {
	st := info.Sys().(*syscall.Stat_t)
	return info.Mode() == 0600 && st.Uid == uint32(os.Geteuid()) && st.Nlink == 1
}
