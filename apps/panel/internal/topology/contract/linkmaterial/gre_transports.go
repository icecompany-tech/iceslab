package linkmaterial

import (
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
)

// NewGRELinkCred issues transport credentials dedicated to a GRE leg.
func NewGRELinkCred(protocol string, port int, congestion string) (LinkCred, error) {
	switch protocol {
	case "shadowsocks":
		return NewGRESS2022LinkCred(port)
	case "hy2", "tuic":
		c, err := NewLinkCred(protocol, port, congestion, nil)
		if err != nil {
			return LinkCred{}, err
		}
		c.Underlay = "gre"
		return c, nil
	case "vless":
		if port < 1 || port > 65535 {
			return LinkCred{}, errors.New("invalid GRE VLESS leg port")
		}
		id, err := uuid.NewRandom()
		if err != nil {
			return LinkCred{}, fmt.Errorf("issue GRE VLESS UUID: %w", err)
		}
		tls, err := newLinkTLS(time.Now())
		if err != nil {
			return LinkCred{}, err
		}
		return LinkCred{Protocol: protocol, Port: port, Underlay: "gre", UUID: id.String(), TLS: tls}, nil
	default:
		return LinkCred{}, errors.New("unknown GRE link protocol")
	}
}

// IsGRELinkCred reports whether material is specific to the corresponding GRE listener.
func IsGRELinkCred(c LinkCred) bool {
	if c.Protocol == "shadowsocks" {
		_, _, ok := GRESS2022Identities(c)
		return ok
	}
	if c.Underlay != "gre" || c.TLS == nil || c.TLS.CertPem == "" || c.TLS.KeyPem == "" || c.Reality != nil {
		return false
	}
	switch c.Protocol {
	case "vless", "tuic":
		id, err := uuid.Parse(c.UUID)
		return err == nil && id != uuid.Nil && (c.Protocol == "vless" || c.Password != "")
	case "hy2":
		return c.AuthPassword != "" && c.ObfsPassword != ""
	default:
		return false
	}
}
