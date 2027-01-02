//go:build linux

package coreinstall

import (
	"bytes"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"math/big"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/corereleases"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/nodematerial"
)

type t25TicketFile struct {
	NodeID      string `json:"nodeId"`
	JobID       string `json:"jobId"`
	Ticket      string `json:"ticket"`
	Signature   string `json:"signature"`
	Certificate string `json:"certificate"`
}

func TestCoreInstallTicketProducer(t *testing.T) {
	if os.Getenv("ICESLAB_T25_TICKET") != "1" {
		t.Skip("set ICESLAB_T25_TICKET=1 in an isolated user and network namespace")
	}
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	requireT25TicketNamespace(t)
	dir := requireT25TicketDir(t)

	if runtime.GOARCH != "amd64" {
		t.Fatal("ticket producer requires amd64")
	}
	jobID := "00000000-0000-4000-8000-000000000101"
	nodeID := "00000000-0000-4000-8000-000000000102"
	file := "Xray-linux-64.zip"
	sha := "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	selection := corereleases.InstallSelection{
		Engine: "xray", Version: "26.3.27", Tag: "v26.3.27", Repository: "owner/repo", Arch: "amd64", File: file,
		URL: "https://github.com/owner/repo/releases/download/v26.3.27/" + file, SHA256: sha,
	}
	issuedAt := time.Now().UTC().Truncate(time.Second)
	ticket, expiresAt, err := buildBinaryTicket(uuid.MustParse(jobID), uuid.MustParse(nodeID), "xray", "amd64", selection, issuedAt)
	if err != nil || !expiresAt.Equal(issuedAt.Add(15*time.Minute)) {
		t.Fatal("failed to build the synthetic binary ticket")
	}
	identity := syntheticT25PanelIdentity(t, issuedAt)
	signed, err := SignTicket(ticket, identity)
	if err != nil {
		t.Fatal("failed to sign the synthetic binary ticket")
	}
	raw, err := json.Marshal(t25TicketFile{
		NodeID: nodeID, JobID: jobID, Ticket: signed.Ticket, Signature: signed.Signature, Certificate: signed.Certificate,
	})
	if err != nil || bytes.Contains(raw, []byte(identity.KeyPEM)) || bytes.Contains(raw, []byte("PRIVATE KEY")) {
		t.Fatal("ticket file contains private key material")
	}
	path := filepath.Join(dir, "tickets.json")
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		t.Fatal("create tickets.json with O_EXCL")
	}
	if _, err := f.Write(raw); err != nil {
		_ = f.Close()
		t.Fatal("write tickets.json")
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		t.Fatal("sync tickets.json")
	}
	if err := f.Close(); err != nil {
		t.Fatal("close tickets.json")
	}
	info, err := os.Lstat(path)
	if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() || info.Mode().Perm() != 0o600 {
		t.Fatal("tickets.json is not a regular 0600 file")
	}
}

func syntheticT25PanelIdentity(t *testing.T, now time.Time) nodematerial.PanelClientIdentity {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal("generate synthetic RSA client key")
	}
	template := &x509.Certificate{
		SerialNumber: big.NewInt(101), Subject: pkix.Name{CommonName: "iceslab-t25-client"},
		NotBefore: now.Add(-time.Minute), NotAfter: now.Add(30 * time.Minute),
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatal("create synthetic RSA client certificate")
	}
	private, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal("marshal synthetic RSA client key")
	}
	return nodematerial.PanelClientIdentity{
		CertPEM: string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})),
		KeyPEM:  string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: private})),
	}
}

func requireT25TicketDir(t *testing.T) string {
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

func requireT25TicketNamespace(t *testing.T) {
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
