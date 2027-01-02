package server

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

// AWGDeviceKeyDirectory is a local, read-only source of per-peer secrets.
// Provision the files out of band and close this directory after stopping
// the adapter. Never include it in the node journal, logs or snapshots.
type AWGDeviceKeyDirectory struct{ root *os.File }

var errDeviceKey = errors.New("AWG device key store unavailable or invalid")

// OpenAWGDeviceKeyDirectory pins the private directory. Walk each component
// without following symlinks. A directory replacement needs an explicit reopen.
func OpenAWGDeviceKeyDirectory(path string) (*AWGDeviceKeyDirectory, error) {
	if !filepath.IsAbs(path) || path == "/" || filepath.Clean(path) != path {
		return nil, errDeviceKey
	}
	const flags = syscall.O_RDONLY | syscall.O_CLOEXEC | syscall.O_DIRECTORY | syscall.O_NOFOLLOW
	fd, err := syscall.Open("/", flags, 0)
	if err != nil {
		return nil, errDeviceKey
	}
	for _, part := range strings.Split(path[1:], "/") {
		next, openErr := syscall.Openat(fd, part, flags, 0)
		_ = syscall.Close(fd)
		if openErr != nil {
			return nil, errDeviceKey
		}
		fd = next
	}
	root := os.NewFile(uintptr(fd), "AWG key directory")
	d := &AWGDeviceKeyDirectory{root: root}
	if !d.private() {
		_ = root.Close()
		return nil, errDeviceKey
	}
	return d, nil
}

func (d *AWGDeviceKeyDirectory) private() bool {
	if d == nil || d.root == nil {
		return false
	}
	info, err := d.root.Stat()
	if err != nil || info.Mode() != os.ModeDir|0700 {
		return false
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	return ok && int(st.Uid) == os.Geteuid() && st.Nlink > 0
}

func (d *AWGDeviceKeyDirectory) Close() error { return d.root.Close() }

// Lookup implements amneziawg.Config.DevicePSK. Only ENOENT means no
// configured key. A pinned peer still requires an exact digest match.
func (d *AWGDeviceKeyDirectory) Lookup(public string) (string, error) {
	if !d.private() || !canonicalAWGSecret(public) {
		return "", errDeviceKey
	}
	sum := sha256.Sum256([]byte(public))
	name := "psk-" + hex.EncodeToString(sum[:])
	conn, err := d.root.SyscallConn()
	if err != nil {
		return "", errDeviceKey
	}
	var fd int
	var openErr error
	err = conn.Control(func(dir uintptr) {
		fd, openErr = syscall.Openat(int(dir), name, syscall.O_RDONLY|syscall.O_CLOEXEC|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	})
	if err != nil {
		return "", errDeviceKey
	}
	if errors.Is(openErr, syscall.ENOENT) {
		return "", nil
	}
	if openErr != nil {
		return "", errDeviceKey
	}
	f := os.NewFile(uintptr(fd), "AWG device key")
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil || info.Mode() != 0600 || (info.Size() != 44 && info.Size() != 45) {
		return "", errDeviceKey
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok || st.Nlink != 1 || int(st.Uid) != os.Geteuid() {
		return "", errDeviceKey
	}
	raw, err := io.ReadAll(io.LimitReader(f, 46))
	defer clear(raw)
	if err != nil || int64(len(raw)) != info.Size() {
		return "", errDeviceKey
	}
	key := string(bytes.TrimSuffix(raw, []byte("\n")))
	if !canonicalAWGSecret(key) || key == public {
		return "", errDeviceKey
	}
	return key, nil
}

func canonicalAWGSecret(value string) bool {
	if len(value) != 44 {
		return false
	}
	decoded, err := base64.StdEncoding.Strict().DecodeString(value)
	defer clear(decoded)
	return err == nil && len(decoded) == 32 && !bytes.Equal(decoded, make([]byte, 32)) && base64.StdEncoding.EncodeToString(decoded) == value
}
