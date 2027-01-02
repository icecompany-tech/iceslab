// Package coreinstall implements the node's fixed, signed software-update protocol.
// Requests contain release metadata only. Host policy authorizes a release independently
// of the panel certificate and is provisioned outside the node agent's writable directories.
package coreinstall

import (
	"bytes"
	"crypto"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"io"
	"regexp"
	"strings"
	"time"

	"github.com/icecompany-tech/iceslab/apps/node/internal/payload"
)

const Socket = "/var/lib/iceslab-core-installer/control.sock"
const Policy = "/etc/iceslab-core-installer"
const State = "/var/lib/iceslab-core-installer"
const Scripts = "/usr/local/lib/iceslab-core-installer"
const Limit = 64 << 10

var ErrLegacyEnrollment = errors.New("enrollment lacks a node ID or panel certificate pin")

var UUID = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
var digestRE = regexp.MustCompile(`^[0-9a-f]{64}$`)

type Identity struct {
	NodeID      string `json:"nodeId"`
	Fingerprint string `json:"fingerprint"`
}

type Envelope struct {
	Ticket      string `json:"ticket"`
	Signature   string `json:"signature"`
	Certificate string `json:"certificate"`
}

type Ticket struct {
	Purpose      string                         `json:"purpose"`
	ID           string                         `json:"id"`
	NodeID       string                         `json:"nodeId"`
	Engine       string                         `json:"engine"`
	Arch         string                         `json:"arch"`
	IssuedAt     time.Time                      `json:"issuedAt"`
	ExpiresAt    time.Time                      `json:"expiresAt"`
	CoreVersions map[string]payload.CoreRelease `json:"coreVersions,omitempty"`
	Recipe       *payload.CoreRecipe            `json:"recipe,omitempty"`
}

type Result struct {
	ID           string `json:"id"`
	Engine       string `json:"engine"`
	Status       string `json:"status"`
	Version      string `json:"version,omitempty"`
	ToolsVersion string `json:"toolsVersion,omitempty"`
	Code         string `json:"code,omitempty"`
}

func strict(data []byte, v any) error {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return err
	}
	if dec.Decode(new(any)) != io.EOF {
		return errors.New("trailing JSON")
	}
	return nil
}

func (id Identity) valid() bool {
	return UUID.MatchString(id.NodeID) && digestRE.MatchString(id.Fingerprint)
}

func (id Identity) verify(job string, env Envelope, now time.Time) (Ticket, string, string) {
	var ticket Ticket
	raw, err := base64.RawURLEncoding.DecodeString(env.Ticket)
	if err != nil || len(raw) > Limit/2 || !id.valid() {
		return ticket, "", "INVALID_TICKET"
	}
	sig, err := base64.RawURLEncoding.DecodeString(env.Signature)
	block, rest := pem.Decode([]byte(env.Certificate))
	if err != nil || block == nil || block.Type != "CERTIFICATE" || strings.TrimSpace(string(rest)) != "" {
		return ticket, "", "INVALID_TICKET"
	}
	fp := sha256.Sum256(block.Bytes)
	if hex.EncodeToString(fp[:]) != id.Fingerprint {
		return ticket, "", "INVALID_TICKET"
	}
	cert, err := x509.ParseCertificate(block.Bytes)
	if err != nil || now.Before(cert.NotBefore) || now.After(cert.NotAfter) {
		return ticket, "", "INVALID_TICKET"
	}
	pub, ok := cert.PublicKey.(*rsa.PublicKey)
	sum := sha256.Sum256(raw)
	if !ok || rsa.VerifyPKCS1v15(pub, crypto.SHA256, sum[:], sig) != nil {
		return ticket, "", "INVALID_TICKET"
	}
	if strict(raw, &ticket) != nil || ticket.Purpose != "iceslab.core-install.v1" || !UUID.MatchString(job) || ticket.ID != job || ticket.NodeID != id.NodeID ||
		ticket.IssuedAt.IsZero() || !ticket.ExpiresAt.After(ticket.IssuedAt) || ticket.ExpiresAt.Sub(ticket.IssuedAt) > 15*time.Minute ||
		ticket.IssuedAt.After(now.Add(30*time.Second)) {
		return ticket, "", "INVALID_TICKET"
	}
	return ticket, hex.EncodeToString(sum[:]), ""
}

type component struct {
	Script string
	Name   string
	Prefix string
}

var engines = map[string]component{
	"xray":          {"bootstrap-xray.sh", "xray", "XRAY"},
	"singbox":       {"bootstrap-singbox.sh", "singbox", "SINGBOX"},
	"hysteria":      {"bootstrap-hysteria.sh", "hysteria", "HYSTERIA"},
	"mieru":         {"bootstrap-mieru.sh", "mita", "MIERU"},
	"mtproto":       {"bootstrap-mtg.sh", "mtg", "MTG"},
	"naive":         {"bootstrap-naive.sh", "", ""},
	"amneziawg":     {"bootstrap-amneziawg.sh", "", ""},
	"tproxy-server": {"bootstrap-telegram-web.sh", "", ""},
}

// Selection is also the format of the host administrator's optional approvals.
// It cannot carry executable commands, script paths, an install directory or environment.
type Selection struct {
	Engine  string              `json:"engine"`
	Arch    string              `json:"arch"`
	Version string              `json:"version,omitempty"`
	SHA256  string              `json:"sha256,omitempty"`
	Recipe  *payload.CoreRecipe `json:"recipe,omitempty"`
}

func (t Ticket) selection(arch string) (Selection, []string, bool) {
	s := Selection{Engine: t.Engine, Arch: t.Arch}
	spec, known := engines[t.Engine]
	if !known || arch == "" || t.Arch != arch {
		return s, nil, false
	}
	if spec.Name == "" {
		if len(t.CoreVersions) != 0 || t.Recipe == nil {
			return s, nil, false
		}
		env, err := t.Recipe.Env(t.Engine, arch)
		s.Recipe = t.Recipe
		return s, env, err == nil
	}
	if t.Recipe != nil || len(t.CoreVersions) != 1 {
		return s, nil, false
	}
	r, ok := t.CoreVersions[spec.Name]
	asset, present := r.Assets[arch]
	if !ok || !present || len(r.Assets) != 1 || r.Commit != "" || !digestRE.MatchString(asset.Sha256) || !r.Catalog {
		return s, nil, false
	}
	lines, warnings := payload.CoreEnv(t.CoreVersions, arch)
	if len(warnings) > 0 || len(lines) < 2 || (r.Catalog && len(lines) != 3) {
		return s, nil, false
	}
	s.Version = strings.TrimPrefix(r.Version, "v")
	s.SHA256 = asset.Sha256
	return s, lines, true
}
