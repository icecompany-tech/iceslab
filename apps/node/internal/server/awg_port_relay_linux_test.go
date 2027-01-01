package server

import (
	"net"
	"os"
	"path/filepath"
	"testing"
)

func TestAWGPortLookupRelay(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "relay.sock")
	if os.Chmod(dir, 0700) != nil {
		t.Fatal("private directory")
	}
	refuse := func(addr string) {
		t.Helper()
		if _, _, err := portLookupDialer(addr); err == nil {
			t.Fatal("untrusted relay")
		}
	}
	refuse(path)
	refuse("relay.sock")
	listen := func() net.Listener {
		ln, e := net.Listen("unix", path)
		if e != nil {
			t.Fatal("private socket")
		}
		if os.Chmod(path, 0600) != nil {
			ln.Close()
			t.Fatal("socket mode")
		}
		return ln
	}
	ln := listen()
	defer ln.Close()
	if os.Symlink(path, filepath.Join(dir, "alias")) != nil {
		t.Fatal("alias")
	}
	refuse(filepath.Join(dir, "alias"))
	refuse(dir + "/./relay.sock")
	if os.Chmod(dir, 0755) != nil {
		t.Fatal("chmod")
	}
	refuse(path)
	if os.Chmod(dir, 0700) != nil || os.Chmod(path, 0660) != nil {
		t.Fatal("chmod")
	}
	refuse(path)
	if os.Chmod(path, 0600) != nil {
		t.Fatal("chmod")
	}
	name, dial, err := portLookupDialer(path)
	if err != nil || name != "127.0.0.1" {
		t.Fatal("valid relay")
	}
	c, err := dial(t.Context())
	if err != nil {
		t.Fatal("private connection")
	}
	c.Close()
	if os.Rename(path, filepath.Join(dir, "old")) != nil {
		t.Fatal("retire relay")
	}
	other := listen()
	defer other.Close()
	if c, err = dial(t.Context()); err == nil {
		c.Close()
		t.Fatal("replaced socket accepted")
	}
}
