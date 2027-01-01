package server

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/netip"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/node/internal/chain"
	"github.com/icecompany-tech/iceslab/apps/node/internal/core/hysteria"
	"github.com/icecompany-tech/iceslab/apps/node/internal/dto"
	wire "github.com/icecompany-tech/iceslab/apps/node/internal/grewire"
)

func (s *greIntentService) authorizeDrawing(authority GREApplyAuthority) greDrawingAuthorizer {
	return func(ctx context.Context, req dto.ApplyInboundsRequest) (greDrawingLease, error) {
		if req.Cascade != nil || req.Chain == nil || len(req.Chain.GRETunnels) != 1 ||
			len(req.Chain.Tunnels) != 0 || len(req.Chain.LinkIngress) != 0 {
			return greDrawingLease{}, chain.ErrGREUnsupported
		}
		material := wire.ChainGRETunnel(req.Chain.GRETunnels[0])
		id, err := uuid.Parse(material.LinkID)
		if err != nil {
			return greDrawingLease{}, chain.ErrGREInvalid
		}
		s.mu.Lock()
		registered, found := s.byLink[id]
		s.mu.Unlock()
		if !found || registered.wire.RemoveOnly || registered.wire.Material != material ||
			registered.wire.Generation != s.boot.Generation || !s.clock().Before(registered.wire.ValidUntil) {
			return greDrawingLease{}, chain.ErrGREUnverified
		}
		if registered.wire.Predecessor != nil {
			fingerprint, err := chain.GREDrawingFingerprint(req.Chain)
			if err != nil || fingerprint != registered.drawing {
				return greDrawingLease{}, chain.ErrGREUnverified
			}
		}
		live, ok := registered.link.coordinator.(interface {
			VerifyActivated(context.Context, uuid.UUID, uint64) error
		})
		if !ok {
			return greDrawingLease{}, chain.ErrGREUnsupported
		}
		digest, ok := ctx.Value(greApplyDigestKey{}).([sha256.Size]byte)
		if !ok {
			return greDrawingLease{}, chain.ErrGREUnverified
		}
		ctx, cancel := context.WithTimeout(ctx, wire.GREProofLifetime/6)
		defer cancel()
		identity := registered.wire.GREIdentity
		proof, err := authority.AuthorizeDrawing(ctx, digest)
		if err != nil {
			return greDrawingLease{}, err
		}
		if len(proof.Links) != 1 || proof.SHA256 != hex.EncodeToString(digest[:]) || !s.clock().Before(proof.ValidUntil) {
			return greDrawingLease{}, chain.ErrGREUnverified
		}
		end := proof.Links[0]
		if end.Target != identity || end.Peer.Phase != wire.GREActivated ||
			!validGREPeerACK(identity, end.Peer, registered.wire, s.clock()) || proof.ValidUntil.After(*end.Peer.ExpiresAt) {
			return greDrawingLease{}, chain.ErrGREUnverified
		}
		handoff, err := greHysteriaHandoff(req, end.Terminal)
		if err != nil {
			return greDrawingLease{}, err
		}
		if err := checkGREEngineDrawingForHandoff(req.Chain.Config, material, end.Terminal, s.multiProtocol, handoff); err != nil {
			return greDrawingLease{}, err
		}
		verify := func(ctx context.Context) error {
			remaining := proof.ValidUntil.Sub(s.clock())
			if remaining <= 0 {
				return chain.ErrGREUnverified
			}
			s.mu.Lock()
			current, found := s.byLink[id]
			s.mu.Unlock()
			if !found || !sameGREIntent(current.wire, registered.wire) {
				return chain.ErrGREStale
			}
			ctx, cancel := context.WithTimeout(ctx, min(remaining, 3*time.Second))
			defer cancel()
			currentProof, err := authority.AuthorizeDrawing(ctx, digest)
			if err != nil || currentProof.SHA256 != proof.SHA256 || len(currentProof.Links) != 1 || currentProof.Links[0].Target != identity ||
				currentProof.Links[0].Terminal != end.Terminal || currentProof.Links[0].Peer.Phase != wire.GREActivated ||
				!currentProof.ValidUntil.Equal(proof.ValidUntil) || !validGREPeerACK(identity, currentProof.Links[0].Peer, registered.wire, s.clock()) {
				return chain.ErrGREUnverified
			}
			return live.VerifyActivated(ctx, identity.AttemptID, registered.link.intent.Revision)
		}
		if err := verify(ctx); err != nil {
			return greDrawingLease{}, err
		}
		return greDrawingLease{until: proof.ValidUntil, verify: verify}, nil
	}
}

type greEngineEndpoint struct {
	Type       string          `json:"type"`
	Tag        string          `json:"tag"`
	Listen     string          `json:"listen,omitempty"`
	ListenPort int             `json:"listen_port,omitempty"`
	Server     string          `json:"server,omitempty"`
	ServerPort int             `json:"server_port,omitempty"`
	Device     string          `json:"bind_interface,omitempty"`
	Source     string          `json:"inet4_bind_address,omitempty"`
	Method     string          `json:"method,omitempty"`
	Password   string          `json:"password,omitempty"`
	Users      []greEngineUser `json:"users,omitempty"`
	TLS        json.RawMessage `json:"tls,omitempty"`
	UUID       json.RawMessage `json:"uuid,omitempty"`
	Obfs       json.RawMessage `json:"obfs,omitempty"`
	Congestion json.RawMessage `json:"congestion_control,omitempty"`
}

// checkGREEngineDrawing only accepts a single GRE peer or an explicitly
// authorized terminal exit. Additional protocols require checked runtime support.
func checkGREEngineDrawing(raw []byte, m wire.ChainGRETunnel, terminal, multiProtocol bool) error {
	return checkGREEngineDrawingForHandoff(raw, m, terminal, multiProtocol, nil)
}

// The engine check sees only sing-box. Bind Hysteria's separate handoff to
// the same drawing before either engine can take the push.
func greHysteriaHandoff(req dto.ApplyInboundsRequest, terminal bool) (*dto.ChainUserCoreSocks, error) {
	userCore := req.Chain.UserCore
	if userCore == nil || userCore.Engine != dto.EngineHysteria {
		if !terminal {
			for _, inbound := range req.Inbounds {
				if inbound.ResolvedEngine() == dto.EngineHysteria {
					return nil, chain.ErrGREInvalid
				}
			}
		}
		return nil, nil
	}
	if terminal || len(req.Chain.Socks) != 1 || req.Chain.Socks[0].Tag <= 0 {
		return nil, chain.ErrGREInvalid
	}
	if _, err := userCore.Payload(); err != nil {
		return nil, chain.ErrGREInvalid
	}
	socks := userCore.Socks
	handoff := hysteria.ChainHandoff{Port: socks.Port, Username: socks.Username, Password: socks.Password}
	if socks.Port != req.Chain.Socks[0].Port || handoff.Validate() != nil {
		return nil, chain.ErrGREInvalid
	}
	return socks, nil
}

func checkGREEngineDrawingForHandoff(raw []byte, m wire.ChainGRETunnel, terminal, multiProtocol bool, handoff *dto.ChainUserCoreSocks) error {
	if len(raw) == 0 || len(raw) > 128<<10 || !validGREJSON(json.NewDecoder(bytes.NewReader(raw)), 0, true) {
		return chain.ErrGREInvalid
	}
	var drawing struct {
		Log struct {
			Level string `json:"level"`
		} `json:"log,omitempty"`
		In    []greEngineEndpoint `json:"inbounds"`
		Out   []greEngineEndpoint `json:"outbounds"`
		Route struct {
			Final string `json:"final"`
		} `json:"route"`
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if d.Decode(&drawing) != nil || d.Decode(new(json.RawMessage)) != io.EOF || len(drawing.In) != 1 || len(drawing.Out) != 1 {
		return chain.ErrGREInvalid
	}
	in, out := drawing.In[0], drawing.Out[0]
	local, err := netip.ParsePrefix(m.LocalInnerCIDR)
	if err != nil || in.Tag == "" || out.Tag == "" || in.Tag == out.Tag || drawing.Route.Final != out.Tag ||
		in.ListenPort < 1 || in.ListenPort > 65535 || in.Device != "" || in.Source != "" || in.Server != "" || in.ServerPort != 0 ||
		out.Listen != "" || out.ListenPort != 0 || len(out.Users) != 0 {
		return chain.ErrGREInvalid
	}
	const ss2022 = "2022-blake3-aes-256-gcm"
	if terminal {
		if in.Listen != local.Addr().String() || out.Type != "direct" || out.Server != "" || out.ServerPort != 0 ||
			out.Device != "" || out.Source != "" || out.Method != "" || out.Password != "" || out.hasTLSOptions() {
			return chain.ErrGREInvalid
		}
		if in.Type != "shadowsocks" {
			if multiProtocol && validGRETLSLeg(in, true) {
				return nil
			}
			return chain.ErrGREInvalid
		}
		if in.hasTLSOptions() || in.Method != ss2022 || !greSS2022Key(in.Password) || len(in.Users) != 1 {
			return chain.ErrGREInvalid
		}
		user := in.Users[0]
		if user.Name == "" || user.Username != "" || user.UUID != nil || !greSS2022Key(user.Password) || user.Password == in.Password {
			return chain.ErrGREInvalid
		}
		return nil
	}
	if in.Type != "socks" || in.Listen != "127.0.0.1" || in.Method != "" || in.Password != "" || in.hasTLSOptions() || len(in.Users) == 0 ||
		out.Server != m.RemoteInner || out.ServerPort < 1 || out.ServerPort > 65535 || out.Device != m.Iface || out.Source != local.Addr().String() {
		return chain.ErrGREInvalid
	}
	var matchingUsers int
	for _, user := range in.Users {
		if user.Password == "" || user.Username == "" || user.Name != "" || user.UUID != nil {
			return chain.ErrGREInvalid
		}
		if handoff != nil && user.Username == handoff.Username {
			if user.Password != handoff.Password {
				return chain.ErrGREInvalid
			}
			matchingUsers++
		}
	}
	if handoff != nil && (in.ListenPort != handoff.Port || matchingUsers != 1) {
		return chain.ErrGREInvalid
	}
	if out.Type != "shadowsocks" {
		if multiProtocol && validGRETLSLeg(out, false) {
			return nil
		}
		return chain.ErrGREInvalid
	}
	serverKey, userKey, hasUser := strings.Cut(out.Password, ":")
	if out.hasTLSOptions() || out.Method != ss2022 || !hasUser || !greSS2022Key(serverKey) || !greSS2022Key(userKey) || serverKey == userKey {
		return chain.ErrGREInvalid
	}
	return nil
}

func greSS2022Key(value string) bool {
	if len(value) != base64.StdEncoding.EncodedLen(32) {
		return false
	}
	raw, err := base64.StdEncoding.Strict().DecodeString(value)
	return err == nil && len(raw) == 32 && base64.StdEncoding.EncodeToString(raw) == value
}

func validGREJSON(d *json.Decoder, depth int, lowercaseOnly bool) bool {
	token, err := d.Token()
	if err != nil || depth > 32 {
		return false
	}
	switch token {
	case json.Delim('{'):
		seen := make(map[string]bool)
		for d.More() {
			token, err := d.Token()
			key, ok := token.(string)
			folded := strings.ToLower(key)
			if err != nil || !ok || lowercaseOnly && key != folded || seen[folded] || !validGREJSON(d, depth+1, lowercaseOnly) {
				return false
			}
			seen[folded] = true
		}
		token, err = d.Token()
		return err == nil && token == json.Delim('}')
	case json.Delim('['):
		for d.More() {
			if !validGREJSON(d, depth+1, lowercaseOnly) {
				return false
			}
		}
		token, err = d.Token()
		return err == nil && token == json.Delim(']')
	default:
		_, delimiter := token.(json.Delim)
		return !delimiter
	}
}
