//go:build linux

package coreinstall

import (
	"crypto/sha256"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

type t25TicketFile struct {
	NodeID      string `json:"nodeId"`
	JobID       string `json:"jobId"`
	Ticket      string `json:"ticket"`
	Signature   string `json:"signature"`
	Certificate string `json:"certificate"`
}

func TestCoreInstallTicketConsumer(t *testing.T) {
	if os.Getenv("ICESLAB_T25_TICKET") != "1" {
		t.Skip("set ICESLAB_T25_TICKET=1 in an isolated user and network namespace")
	}
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	requireT25ConsumerNamespace(t)
	dir := requireT25ConsumerTicketDir(t)
	if runtime.GOARCH != "amd64" {
		t.Fatal("ticket consumer requires amd64")
	}

	path := filepath.Join(dir, "tickets.json")
	info, err := os.Lstat(path)
	if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() || info.Mode().Perm() != 0o600 {
		t.Fatal("tickets.json is not a regular 0600 file")
	}
	f, err := os.Open(path)
	if err != nil {
		t.Fatal("open tickets.json")
	}
	raw, readErr := io.ReadAll(io.LimitReader(f, Limit+1))
	closeErr := f.Close()
	if readErr != nil || closeErr != nil || len(raw) > Limit {
		t.Fatal("read tickets.json")
	}
	if bytesContainsPrivateKey(raw) {
		t.Fatal("tickets.json contains private key material")
	}
	var file t25TicketFile
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&file); err != nil {
		t.Fatal("tickets.json has an invalid envelope")
	}
	if err := dec.Decode(new(any)); err != io.EOF {
		t.Fatal("tickets.json has an invalid envelope")
	}
	identity := Identity{NodeID: file.NodeID, Fingerprint: certificateFingerprint(t, file.Certificate)}
	ticket, digest, code := identity.verify(file.JobID, Envelope{
		Ticket: file.Ticket, Signature: file.Signature, Certificate: file.Certificate,
	}, time.Now().UTC())
	if code != "" || digest == "" {
		t.Fatal("node identity rejected the signed core-install ticket")
	}
	if ticket.Purpose != "iceslab.core-install.v1" || ticket.ID != file.JobID || ticket.NodeID != file.NodeID ||
		ticket.Engine != "xray" || ticket.Arch != "amd64" || len(ticket.CoreVersions) != 1 {
		t.Fatal("ticket identity or component scope is incorrect")
	}
	release, ok := ticket.CoreVersions["xray"]
	asset, assetOK := release.Assets["amd64"]
	const (
		wantVersion = "26.3.27"
		wantTag     = "v26.3.27"
		wantRepo    = "owner/repo"
		wantFile    = "Xray-linux-64.zip"
		wantURL     = "https://github.com/owner/repo/releases/download/v26.3.27/Xray-linux-64.zip"
		wantSHA     = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	)
	if !ok || !release.Catalog || release.Version != wantVersion || release.Tag != wantTag || release.Repo != wantRepo ||
		len(release.Assets) != 1 || !assetOK || asset.File != wantFile || asset.URL != wantURL || asset.Sha256 != wantSHA {
		t.Fatal("ticket does not carry the exact xray amd64 release artifact")
	}
	selection, variables, selected := ticket.selection("amd64")
	wantVariables := []string{"XRAY_CATALOG_URL=" + wantURL, "XRAY_VERSION=" + wantVersion, "XRAY_SHA256=" + wantSHA}
	if !selected || selection.Engine != "xray" || selection.Arch != "amd64" || selection.Version != wantVersion || selection.SHA256 != wantSHA ||
		!slices.Equal(variables, wantVariables) {
		t.Fatal("ticket selection did not produce the exact xray variables")
	}
	if _, _, selected := ticket.selection("arm64"); selected {
		t.Fatal("ticket accepted a mismatched architecture")
	}
}

func certificateFingerprint(t *testing.T, certPEM string) string {
	t.Helper()
	block, rest := pem.Decode([]byte(certPEM))
	if block == nil || block.Type != "CERTIFICATE" || strings.TrimSpace(string(rest)) != "" {
		t.Fatal("invalid client certificate")
	}
	if _, err := x509.ParseCertificate(block.Bytes); err != nil {
		t.Fatal("unparseable client certificate")
	}
	digest := sha256.Sum256(block.Bytes)
	return hex.EncodeToString(digest[:])
}

func bytesContainsPrivateKey(raw []byte) bool {
	return strings.Contains(string(raw), "PRIVATE KEY")
}

func requireT25ConsumerTicketDir(t *testing.T) string {
	t.Helper()
	dir := os.Getenv("ICESLAB_T25_TICKET_DIR")
	if dir == "" {
		t.Fatal("ICESLAB_T25_TICKET_DIR is required")
	}
	info, err := os.Lstat(dir)
	if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.IsDir() || info.Mode().Perm() != 0o700 {
		t.Fatal("ticket directory must be a regular 0700 directory")
	}
	return dir
}

func requireT25ConsumerNamespace(t *testing.T) {
	t.Helper()
	for _, ns := range []struct{ kind, env string }{{"user", "ICESLAB_T25_PARENT_USER"}, {"net", "ICESLAB_T25_PARENT_NET"}} {
		parent := os.Getenv(ns.env)
		prefix := ns.kind + ":["
		if !strings.HasPrefix(parent, prefix) || !strings.HasSuffix(parent, "]") {
			t.Fatalf("%s parent must be a readlink namespace value", ns.kind)
		}
		inode, err := strconv.ParseUint(strings.TrimSuffix(strings.TrimPrefix(parent, prefix), "]"), 10, 64)
		if err != nil || inode == 0 {
			t.Fatalf("invalid %s parent namespace", ns.kind)
		}
		info, err := os.Stat("/proc/thread-self/ns/" + ns.kind)
		if err != nil {
			t.Fatalf("read current %s namespace", ns.kind)
		}
		st, ok := info.Sys().(*syscall.Stat_t)
		if !ok || st.Ino == 0 || uint64(st.Ino) == inode {
			t.Fatalf("test is not isolated from the parent %s namespace", ns.kind)
		}
	}
	mapping, err := os.ReadFile("/proc/self/uid_map")
	fields := strings.Fields(string(mapping))
	if err != nil || os.Geteuid() != 0 || len(fields) != 3 || fields[0] != "0" || fields[2] != "1" {
		t.Fatal("test requires a single mapped-root UID")
	}
	if outer, err := strconv.ParseUint(fields[1], 10, 32); err != nil || outer == 0 {
		t.Fatal("test requires an unprivileged parent UID")
	}
}
