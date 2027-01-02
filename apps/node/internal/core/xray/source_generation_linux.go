//go:build linux

package xray

import (
	"encoding/binary"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

func openSourcePublication(path string) (*os.File, error) {
	return os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
}

func sourceChangeTime(info os.FileInfo) (time.Time, bool) {
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return time.Time{}, false
	}
	return time.Unix(int64(stat.Ctim.Sec), int64(stat.Ctim.Nsec)), true
}

func (s *sourceSupervisor) executableAt(pid int) bool {
	if pid <= 0 {
		return false
	}
	info, err := os.Stat(fmt.Sprintf("/proc/%d/exe", pid))
	return err == nil && s.executable.matches(info)
}

func ownsSourceAPISocket(pid, port int) bool {
	proc := fmt.Sprintf("/proc/%d", pid)
	raw, err := os.ReadFile(filepath.Join(proc, "net", "tcp"))
	if err != nil {
		return false
	}
	loopback := binary.NativeEndian.Uint32([]byte{127, 0, 0, 1})
	address := fmt.Sprintf("%08X:%04X", loopback, port)
	var inode string
	for _, line := range strings.Split(string(raw), "\n") {
		fields := strings.Fields(line)
		if len(fields) > 9 && fields[1] == address && fields[3] == "0A" && fields[9] != "0" {
			if inode != "" {
				return false
			}
			inode = fields[9]
		}
	}
	if inode == "" {
		return false
	}
	fds, err := os.ReadDir(filepath.Join(proc, "fd"))
	if err != nil {
		return false
	}
	want := "socket:[" + inode + "]"
	for _, fd := range fds {
		if link, err := os.Readlink(filepath.Join(proc, "fd", fd.Name())); err == nil && link == want {
			return true
		}
	}
	return false
}
