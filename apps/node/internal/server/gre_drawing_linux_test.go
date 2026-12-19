package server

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/node/internal/chain"
	"github.com/icecompany-tech/iceslab/apps/node/internal/dto"
	wire "github.com/icecompany-tech/iceslab/apps/node/internal/grewire"
)

const (
	greDrawingServerKey = "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA="
	greDrawingUserKey   = "AQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQE="
	greEntryDrawing     = `{"inbounds":[{"type":"socks","tag":"local","listen":"127.0.0.1","listen_port":26001,"users":[{"username":"synthetic","password":"synthetic"}]}],"outbounds":[{"type":"shadowsocks","tag":"gre-peer","server":"172.23.197.2","server_port":27003,"bind_interface":"gre-l3","inet4_bind_address":"172.23.197.1","method":"2022-blake3-aes-256-gcm","password":"` + greDrawingServerKey + `:` + greDrawingUserKey + `"}],"route":{"final":"gre-peer"}}`
)

func TestGREEngineDrawingRejectsFallbackAndWrongBinding(t *testing.T) {
	m := wire.ChainGRETunnel{Iface: "gre-l3", LocalInnerCIDR: "172.23.197.1/32", RemoteInner: "172.23.197.2"}
	if err := checkGREEngineDrawing([]byte(greEntryDrawing), m, false, false); err != nil {
		t.Fatal(err)
	}
	const terminal = `{"inbounds":[{"type":"shadowsocks","tag":"leg-in","listen":"172.23.197.1","listen_port":27003,"method":"2022-blake3-aes-256-gcm","password":"` + greDrawingServerKey + `","users":[{"name":"synthetic","password":"` + greDrawingUserKey + `"}]}],"outbounds":[{"type":"direct","tag":"exit"}],"route":{"final":"exit"}}`
	if err := checkGREEngineDrawing([]byte(terminal), m, true, false); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ name, old, replacement string }{
		{"direct fallback", `"route":{"final":"gre-peer"}`, `"route":{"final":"direct"}`},
		{"detour", `"tag":"gre-peer"`, `"tag":"gre-peer","detour":"direct"`},
		{"public target", `"server":"172.23.197.2"`, `"server":"198.51.100.3"`},
		{"unbound source", `"inet4_bind_address":"172.23.197.1",`, ``},
		{"foreign interface", `"bind_interface":"gre-l3"`, `"bind_interface":"awg-l1"`},
		{"second outbound", `}],"route"`, `},{"type":"direct","tag":"escape"}],"route"`},
		{"duplicate key", `"server":"172.23.197.2"`, `"server":"198.51.100.3","server":"172.23.197.2"`},
		{"case ambiguity", `"server":"172.23.197.2"`, `"Server":"172.23.197.2"`},
		{"AES-128", `aes-256-gcm`, `aes-128-gcm`},
		{"missing user key", `:` + greDrawingUserKey, ``},
		{"short user key", greDrawingUserKey, `AQEBAQEBAQEBAQEBAQEBAQ==`},
		{"reused server key", greDrawingUserKey, greDrawingServerKey},
		{"additional identity", greDrawingUserKey, greDrawingUserKey + `:` + greDrawingUserKey},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := checkGREEngineDrawing([]byte(strings.Replace(greEntryDrawing, tc.old, tc.replacement, 1)), m, false, false); err == nil {
				t.Fatal("unsafe drawing was admitted")
			}
		})
	}
	if err := checkGREEngineDrawing([]byte(strings.Replace(terminal, "172.23.197.1", "0.0.0.0", 1)), m, true, false); err == nil {
		t.Fatal("terminal exposed a wildcard listener")
	}
	for _, tc := range []struct{ name, drawing string }{
		{"absent user", strings.Replace(terminal, `{"name":"synthetic","password":"`+greDrawingUserKey+`"}`, "", 1)},
		{"extra user", strings.Replace(terminal, `"name":"synthetic","password":"`+greDrawingUserKey+`"}`, `"name":"synthetic","password":"`+greDrawingUserKey+`"},{"name":"second","password":"`+greDrawingUserKey+`"}`, 1)},
		{"wrong user field", strings.Replace(terminal, `"name":"synthetic"`, `"username":"synthetic"`, 1)},
		{"reused server key", strings.Replace(terminal, greDrawingUserKey, greDrawingServerKey, 1)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := checkGREEngineDrawing([]byte(tc.drawing), m, true, false); err == nil {
				t.Fatal("invalid terminal identity was admitted")
			}
		})
	}
}

type greDrawingAuthorityFake struct {
	*greStartupAuthority
	proof wire.GREDrawingProof
}

func (f *greDrawingAuthorityFake) AuthorizeDrawing(_ context.Context, digest [sha256.Size]byte) (wire.GREDrawingProof, error) {
	p := f.proof
	if p.SHA256 == "" {
		p.SHA256 = hex.EncodeToString(digest[:])
	}
	return p, nil
}

type greActiveCoordinatorFake struct {
	*greControlFake
	open bool
}

func (f *greActiveCoordinatorFake) VerifyActivated(_ context.Context, _ uuid.UUID, revision uint64) error {
	if !f.open || revision != 7 {
		return chain.ErrGREUnverified
	}
	return nil
}

func TestGREDrawingRequiresPeerProofAndCurrentKernelLease(t *testing.T) {
	now := time.Now().UTC()
	id := wire.GREIdentity{LinkID: uuid.New(), AttemptID: uuid.New(), NodeID: uuid.New(), PeerNodeID: uuid.New(),
		Generation: uuid.New(), PeerGeneration: uuid.New(), Revision: "7"}
	m := wire.ChainGRETunnel{LinkID: id.LinkID.String(), Revision: id.Revision, Iface: "gre-l3", LocalInnerCIDR: "172.23.197.1/32", RemoteInner: "172.23.197.2"}
	expires := now.Add(15 * time.Second)
	intent := wire.GREAdmittedIntent{GREIdentity: id, Material: m, ValidUntil: expires}
	peer := id
	peer.NodeID, peer.PeerNodeID, peer.Generation, peer.PeerGeneration = id.PeerNodeID, id.NodeID, id.PeerGeneration, id.Generation
	coordinator := &greActiveCoordinatorFake{greControlFake: &greControlFake{}, open: true}
	service := &greIntentService{boot: wire.GREGeneration{NodeID: id.NodeID, Generation: id.Generation}, clock: func() time.Time { return now },
		byLink: map[uuid.UUID]registeredGREIntent{id.LinkID: {wire: intent, link: greControlLink{coordinator: coordinator, intent: chain.GREAttempt{Revision: 7}}}}}
	req := dto.ApplyInboundsRequest{Chain: &dto.NodeChain{Engine: chain.Engine, Config: json.RawMessage(greEntryDrawing), GRETunnels: []dto.ChainGRETunnel{dto.ChainGRETunnel(m)}}}
	authority := &greDrawingAuthorityFake{proof: wire.GREDrawingProof{Links: []wire.GREDrawingLinkProof{{Target: id,
		Peer: wire.GREACK{GREIdentity: peer, Phase: wire.GREActivated, ExpiresAt: &expires}}}, ValidUntil: expires}}
	authorize := service.authorizeDrawing(authority)
	body, marshalErr := json.Marshal(req)
	if marshalErr != nil {
		t.Fatal(marshalErr)
	}
	ctx := context.WithValue(t.Context(), greApplyDigestKey{}, sha256.Sum256(body))
	lease, err := authorize(ctx, req)
	if err != nil || lease.verify(t.Context()) != nil {
		t.Fatalf("active drawing denied: %v", err)
	}
	coordinator.open = false
	if err := lease.verify(t.Context()); !errors.Is(err, chain.ErrGREUnverified) {
		t.Fatalf("revoked kernel lease: %v", err)
	}
	coordinator.open = true
	authority.proof.Links[0].Peer.Generation = uuid.New()
	if _, err := authorize(ctx, req); !errors.Is(err, chain.ErrGREUnverified) {
		t.Fatalf("foreign generation: %v", err)
	}
	authority.proof.Links[0].Peer.Generation = peer.Generation
	authority.proof.SHA256 = "wrong"
	if _, err := authorize(ctx, req); !errors.Is(err, chain.ErrGREUnverified) {
		t.Fatalf("different drawing: %v", err)
	}
	now = expires
	if err := lease.verify(t.Context()); !errors.Is(err, chain.ErrGREUnverified) {
		t.Fatalf("expired proof: %v", err)
	}
}

func TestGREApplyRestoreAndLegacyFallbackRefuseBeforeAdapters(t *testing.T) {
	store := filepath.Join(t.TempDir(), "inbounds.json")
	core := &cascadeCore{fakeCore: fakeCore{name: "vless", engine: "xray", running: true}}
	s, _ := newGeoServer(t, store, core)
	s.cfg.Chain = chain.New(chain.Config{})
	s.greAuthorize = func(context.Context, dto.ApplyInboundsRequest) (greDrawingLease, error) {
		return greDrawingLease{}, chain.ErrGREUnverified
	}
	req := dto.ApplyInboundsRequest{Chain: &dto.NodeChain{Engine: chain.Engine, Config: json.RawMessage(greEntryDrawing),
		GRETunnels: []dto.ChainGRETunnel{{LinkID: uuid.NewString(), Revision: "7"}}}}
	if err := writePushStore(store, req); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(store)
	if err != nil {
		t.Fatal(err)
	}
	s.restoreFromStore(t.Context())
	for _, body := range [][]byte{before, []byte(`{"cascade":{"engine":"xray","fragments":{"outbounds":[]}},"inbounds":[]}`)} {
		if rr := do(s, http.MethodPost, "/applyInbounds", body, nil); rr.Code != http.StatusConflict {
			t.Fatalf("unexpected Apply result: %d %s", rr.Code, rr.Body)
		}
	}
	after, err := os.ReadFile(store)
	if err != nil || !bytes.Equal(before, after) || len(core.got) != 0 || s.cfg.Chain.Accepted() != nil {
		t.Fatalf("unverified drawing changed state: %v", err)
	}
}
