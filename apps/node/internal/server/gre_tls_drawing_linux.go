package server

import (
	"bytes"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"strings"

	"github.com/google/uuid"
)

const greTLSName = "link.iceslab.local"

type greEngineUser struct {
	Name     string          `json:"name,omitempty"`
	Username string          `json:"username,omitempty"`
	Password string          `json:"password"`
	UUID     json.RawMessage `json:"uuid,omitempty"`
}

func (e greEngineEndpoint) hasTLSOptions() bool {
	return e.TLS != nil || e.UUID != nil || e.Obfs != nil || e.Congestion != nil
}

func validGRETLS(raw json.RawMessage, inbound bool) bool {
	keys := []string{"enabled", "server_name", "certificate", "insecure"}
	if inbound {
		keys[3] = "key"
	}
	fields, err := readGREObject(bytes.NewReader(raw), keys...)
	if err != nil || !bytes.Equal(fields["enabled"], []byte("true")) ||
		!inbound && !bytes.Equal(fields["insecure"], []byte("false")) || greJSONString(fields["server_name"]) != greTLSName {
		return false
	}
	var lines []string
	if json.Unmarshal(fields["certificate"], &lines) != nil {
		return false
	}
	cert := []byte(strings.Join(lines, "\n"))
	block, rest := pem.Decode(cert)
	// One self-signed non-CA leaf. Allowing a CA or a bundle would widen the
	// pinned peer to every certificate issued under that trust root.
	if block == nil || block.Type != "CERTIFICATE" || len(block.Headers) != 0 || len(bytes.TrimSpace(rest)) != 0 {
		return false
	}
	leaf, err := x509.ParseCertificate(block.Bytes)
	if err != nil || leaf.IsCA || !bytes.Equal(leaf.RawIssuer, leaf.RawSubject) ||
		len(leaf.DNSNames) != 1 || leaf.DNSNames[0] != greTLSName || len(leaf.IPAddresses) != 0 ||
		leaf.CheckSignature(leaf.SignatureAlgorithm, leaf.RawTBSCertificate, leaf.Signature) != nil {
		return false
	}
	roots := x509.NewCertPool()
	roots.AddCert(leaf)
	if _, err := leaf.Verify(x509.VerifyOptions{DNSName: greTLSName, Roots: roots}); err != nil {
		return false
	}
	if !inbound {
		return true
	}
	if json.Unmarshal(fields["key"], &lines) != nil {
		return false
	}
	key := []byte(strings.Join(lines, "\n"))
	if block, rest := pem.Decode(key); block == nil || len(bytes.TrimSpace(rest)) != 0 {
		return false
	}
	_, err = tls.X509KeyPair(cert, key)
	return err == nil
}

func greJSONString(raw json.RawMessage) string {
	var value string
	if json.Unmarshal(raw, &value) != nil {
		return ""
	}
	return value
}

func validGREUserID(raw json.RawMessage) bool {
	value := greJSONString(raw)
	id, err := uuid.Parse(value)
	return err == nil && id != uuid.Nil && id.String() == value
}

func validGRETLSLeg(e greEngineEndpoint, inbound bool) bool {
	if e.Method != "" || !validGRETLS(e.TLS, inbound) {
		return false
	}
	identity, password := e.UUID, e.Password
	if inbound {
		if e.UUID != nil || e.Password != "" || len(e.Users) != 1 || e.Users[0].Username != "" {
			return false
		}
		identity, password = e.Users[0].UUID, e.Users[0].Password
	}
	switch e.Type {
	case "vless":
		return validGREUserID(identity) && password == "" && e.Obfs == nil && e.Congestion == nil
	case "hysteria2":
		obfs, err := readGREObject(bytes.NewReader(e.Obfs), "type", "password")
		return identity == nil && password != "" && e.Congestion == nil && err == nil &&
			greJSONString(obfs["type"]) == "salamander" && greJSONString(obfs["password"]) != ""
	case "tuic":
		congestion := greJSONString(e.Congestion)
		return validGREUserID(identity) && password != "" && e.Obfs == nil &&
			(congestion == "bbr" || congestion == "cubic" || congestion == "new_reno")
	default:
		return false
	}
}
