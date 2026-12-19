// Package nodematerial issues the installation payload consumed by iceslab-node.
package nodematerial

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net"
	"net/netip"
	"net/url"
	"strings"
	"time"

	"github.com/google/uuid"
)

// Input carries a validated node and the install catalog resolved for that node.
// CoreRecipes contains the selected recipes, without their database revision wrappers.
type Input struct {
	NodeID                  uuid.UUID
	Name, Address, PanelURL string
	HeartbeatSecret         []byte
	CoreVersions            map[string]json.RawMessage
	CoreRecipes             map[string]map[string]string
}

// Result must only leave the panel once the caller's transaction has committed.
type Result struct {
	Payload        string
	CABootstrapped bool
}

type envelope struct {
	NodeCertPEM            string                       `json:"nodeCertPem"`
	NodeKeyPEM             string                       `json:"nodeKeyPem"`
	CACertPEM              string                       `json:"caCertPem"`
	PanelURL               string                       `json:"panelUrl"`
	NodeID                 string                       `json:"nodeId"`
	HeartbeatToken         string                       `json:"heartbeatToken"`
	PanelClientFingerprint string                       `json:"panelClientFingerprint"`
	CoreVersions           map[string]json.RawMessage   `json:"coreVersions"`
	CoreRecipes            map[string]map[string]string `json:"coreRecipes,omitempty"`
}

func (in Input) valid() bool {
	u, err := url.Parse(in.PanelURL)
	return err == nil && u.Hostname() != "" && (u.Scheme == "https" || u.Scheme == "http") && u.User == nil &&
		in.NodeID.Version() == 4 && in.NodeID.Variant() == uuid.RFC4122 && in.Name != "" && in.Address != "" && len(in.HeartbeatSecret) == 32
}

func build(in Input, root, client identity, now time.Time) (string, error) {
	t, err := templateFor(in.Name, now, time.Hour*24*365)
	if err != nil {
		return "", err
	}
	host := in.Address
	if h, _, e := net.SplitHostPort(host); e == nil {
		host = h
	}
	if ip, e := netip.ParseAddr(host); e == nil {
		t.IPAddresses = []net.IP{ip.AsSlice()}
	} else {
		if host == "" || strings.ContainsAny(host, "\x00/:*") {
			return "", errors.New("invalid node certificate name")
		}
		t.DNSNames = []string{host}
	}
	t.ExtKeyUsage = nodeUsages()
	node, err := mint(t, root)
	if err != nil {
		return "", err
	}
	pin := sha256.Sum256(client.cert.Raw)
	id := in.NodeID.String()
	mac := hmac.New(sha256.New, in.HeartbeatSecret)
	_, _ = mac.Write([]byte(id))
	releases := in.CoreVersions
	if releases == nil {
		releases = map[string]json.RawMessage{}
	}
	raw, err := json.Marshal(envelope{
		NodeCertPEM: node.pem, NodeKeyPEM: node.keyPEM, CACertPEM: root.pem, PanelURL: in.PanelURL, NodeID: id,
		HeartbeatToken:         id + "." + base64.RawURLEncoding.EncodeToString(mac.Sum(nil)),
		PanelClientFingerprint: hex.EncodeToString(pin[:]), CoreVersions: releases, CoreRecipes: in.CoreRecipes})
	if err != nil {
		return "", errors.New("invalid installation catalog")
	}
	return base64.RawURLEncoding.EncodeToString(raw), nil
}
