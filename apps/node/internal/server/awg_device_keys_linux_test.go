package server

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

func TestAWGDevicePrivateKeyDirectory(t *testing.T) {
	path := filepath.Join(t.TempDir(), "store")
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal("private key fixture failed")
		}
	}
	must(os.Mkdir(path, 0700))
	dir, err := OpenAWGDeviceKeyDirectory(path)
	must(err)
	defer func() {
		if err := dir.Close(); err != nil {
			t.Error("key directory close failed")
		}
	}()
	pub := base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{1}, 32))
	key := base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{2}, 32))
	file := filepath.Join(path, fmt.Sprintf("psk-%x", sha256.Sum256([]byte(pub))))
	if v, err := dir.Lookup(pub); v != "" || err != nil {
		t.Fatal("unconfigured lookup")
	}
	reject := func() {
		t.Helper()
		if v, err := dir.Lookup(pub); v != "" || !errors.Is(err, errDeviceKey) {
			t.Fatal("unsafe key accepted")
		}
	}
	for _, input := range []string{"", pub, key + "\n\n", key + "\x00", base64.StdEncoding.EncodeToString(make([]byte, 32))} {
		must(os.WriteFile(file, []byte(input), 0600))
		reject()
	}
	for _, input := range []string{key, key + "\n"} {
		must(os.WriteFile(file, []byte(input), 0600))
		if got, err := dir.Lookup(pub); err != nil || got != key {
			t.Fatal("private device secret was not read")
		}
	}
	must(os.Chmod(path, 0755))
	reject()
	if opened, err := OpenAWGDeviceKeyDirectory(path); err == nil {
		must(opened.Close())
		t.Fatal("accepted readable store")
	}
	must(os.Chmod(path, 0700))
	must(os.Chmod(file, 0644))
	reject()
	must(os.Chmod(file, 0600))
	must(os.Link(file, file+".link"))
	reject()
	must(os.Remove(file))
	must(os.Symlink(file+".link", file))
	reject()
	must(os.Remove(file))
	must(syscall.Mkfifo(file, 0600))
	reject()
	must(os.Symlink(path, path+".link"))
	if opened, err := OpenAWGDeviceKeyDirectory(path + ".link"); err == nil {
		must(opened.Close())
		t.Fatal("accepted linked directory")
	}
}
