package amneziawg

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

// ManagedInterfacesAbsent is an alternative to an AWG adapter receipt on a
// Linux node without the tools. Check the systemd node's network namespace
// and configuration, since a private container can have an empty view of both.
func ManagedInterfacesAbsent(iface string) bool {
	return managedNamespaceAbsent("/", iface)
}

func managedNamespaceAbsent(root, iface string) bool {
	init, err := os.ReadFile(filepath.Join(root, "proc/1/comm"))
	if err != nil || !bytes.Equal(bytes.TrimSpace(init), []byte("systemd")) {
		return false
	}
	for _, marker := range []string{"/.dockerenv", "/run/.containerenv", "/run/systemd/container"} {
		if !pathMissing(filepath.Join(root, marker)) {
			return false
		}
	}
	self, err := os.Stat(filepath.Join(root, "proc/self/ns/net"))
	if err != nil {
		return false
	}
	host, err := os.Stat(filepath.Join(root, "proc/1/ns/net"))
	if err != nil || !os.SameFile(self, host) {
		return false
	}
	// ProtectSystem can give the service its own mount namespace. Check both
	// views of the same paths so a masked config never counts as absent.
	for _, root := range []string{root, filepath.Join(root, "proc/1/root")} {
		netDir := filepath.Join(root, "sys/class/net")
		var fs syscall.Statfs_t
		const sysfsMagic = 0x62656572
		if syscall.Statfs(netDir, &fs) != nil || fs.Type != sysfsMagic {
			return false
		}
		loopback, err := os.ReadFile(filepath.Join(netDir, "lo/ifindex"))
		if err != nil || !bytes.Equal(bytes.TrimSpace(loopback), []byte("1")) || !managedPathsAbsent(root, iface) {
			return false
		}
	}
	return true
}

func pathMissing(path string) bool {
	_, err := os.Lstat(path)
	return errors.Is(err, os.ErrNotExist)
}

func managedPathsAbsent(root, iface string) bool {
	if !filepath.IsLocal(iface) || filepath.Base(iface) != iface || iface == "." || iface == V3Interface || len(iface) > 15 || strings.ContainsRune(iface, 0) {
		return false
	}
	for _, name := range []string{iface, V3Interface} {
		if !pathMissing(filepath.Join(root, "sys/class/net", name)) {
			return false
		}
	}
	// ENOENT below a dangling symlink is not evidence of a clean directory.
	etc := filepath.Join(root, "etc")
	st, err := os.Stat(etc)
	if err != nil || !st.IsDir() {
		return false
	}
	dir := etc
	for _, component := range strings.Split(strings.TrimPrefix(defaultConfigDir, "/etc/"), "/") {
		dir = filepath.Join(dir, component)
		st, err = os.Lstat(dir)
		if errors.Is(err, os.ErrNotExist) {
			return true
		}
		if err != nil || !st.IsDir() {
			return false
		}
	}
	for _, name := range []string{iface, V3Interface} {
		config := filepath.Join(dir, name+".conf")
		if !pathMissing(config) || !pathMissing(peerStatePath(config)) {
			return false
		}
	}
	return true
}
