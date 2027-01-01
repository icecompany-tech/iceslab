package server

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/node/internal/chain"
	"github.com/icecompany-tech/iceslab/apps/node/internal/core"
	"github.com/icecompany-tech/iceslab/apps/node/internal/core/hysteria"
	"github.com/icecompany-tech/iceslab/apps/node/internal/dto"
	wire "github.com/icecompany-tech/iceslab/apps/node/internal/grewire"
	"github.com/icecompany-tech/iceslab/apps/node/internal/payload"
)

type greHysteriaApplyServer struct {
	server                       *Server
	engineChecks                 int
	engineConfig, hysteriaConfig string
}

func newGREHysteriaApplyServer(t *testing.T, storePath string) *greHysteriaApplyServer {
	t.Helper()
	f := &greHysteriaApplyServer{}
	dir := t.TempDir()
	binary := filepath.Join(dir, "engine-stub")
	if err := os.WriteFile(binary, []byte("#!/bin/sh\nexec /bin/sleep 60\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	f.engineConfig, f.hysteriaConfig = filepath.Join(dir, "chain.json"), filepath.Join(dir, "hysteria.yaml")
	manager := chain.New(chain.Config{
		BinaryPath: binary, ConfigPath: f.engineConfig, Logger: logger,
		ListLinks: func() ([]string, error) { return nil, nil },
		Run: func(_ context.Context, _ string, args ...string) ([]byte, error) {
			switch args[0] {
			case "check":
				f.engineChecks++
				return nil, nil
			case "version":
				return []byte("sing-box version 1.13.14\n"), nil
			default:
				return nil, errors.New("unexpected fixture command")
			}
		},
	})
	t.Cleanup(func() {
		if err := manager.Apply(context.Background(), nil); err != nil {
			t.Error("stop fixture chain")
		}
	})
	hy := hysteria.New(hysteria.Config{ConfigPath: f.hysteriaConfig, Hostname: "node.example.test"}, logger)
	s, err := New(Config{Logger: logger, Payload: &payload.Payload{}, Adapters: []core.CoreAdapter{hy}, Chain: manager, InboundsStorePath: storePath})
	if err != nil {
		t.Fatal(err)
	}
	f.server = s
	return f
}

func TestGREHysteriaHandoffApply(t *testing.T) {
	t.Setenv("PATH", t.TempDir()) // Keep firewall and service commands unavailable.
	storePath := filepath.Join(t.TempDir(), "inbounds.json")
	f := newGREHysteriaApplyServer(t, storePath)
	s, manager := f.server, f.server.cfg.Chain
	id := wire.GREIdentity{NodeID: uuid.New(), Generation: uuid.New(), PeerNodeID: uuid.New(), PeerGeneration: uuid.New(),
		LinkID: uuid.New(), AttemptID: uuid.New(), Revision: "7"}
	material := greHysteriaTestMaterial(id)
	deadline := time.Now().UTC().Add(25 * time.Second)
	intent := wire.GREAdmittedIntent{GREIdentity: id, Material: material, ValidUntil: deadline}
	coordinator := &greActiveCoordinatorFake{greControlFake: &greControlFake{}, open: true}
	service := &greIntentService{
		boot: wire.GREGeneration{NodeID: id.NodeID, Generation: id.Generation}, clock: time.Now,
		byLink: map[uuid.UUID]registeredGREIntent{id.LinkID: {wire: intent, link: greControlLink{coordinator: coordinator, intent: chain.GREAttempt{Revision: 7}}}},
	}
	authority := &greDrawingAuthorityFake{proof: wire.GREDrawingProof{ValidUntil: deadline, Links: []wire.GREDrawingLinkProof{
		{Target: id, Peer: wire.GREACK{GREIdentity: greOtherEnd(id), Phase: wire.GREActivated, ExpiresAt: &deadline}},
	}}}
	s.greAuthorize = service.authorizeDrawing(authority)

	request := func() dto.ApplyInboundsRequest { return greHysteriaTestRequest(material) }
	apply := func(t *testing.T, req dto.ApplyInboundsRequest, wantStatus int) {
		t.Helper()
		applyGREHysteriaTest(t, s, greSmokeJSON(t, req), wantStatus)
	}
	good := request()
	apply(t, good, http.StatusOK)
	yaml, err := os.ReadFile(f.hysteriaConfig)
	if err != nil {
		t.Fatal(err)
	}
	handoff := "\noutbounds:\n  - name: chain\n    type: socks5\n    socks5:\n" +
		"      addr: 127.0.0.1:26007\n      username: " + good.Chain.UserCore.Socks.Username + "\n      password: " + good.Chain.UserCore.Socks.Password + "\n"
	if !strings.HasSuffix(string(yaml), handoff) {
		t.Fatal("Hysteria did not render the sole GRE listener and credentials")
	}
	accepted := manager.Accepted()
	if f.engineChecks != 1 || accepted == nil || len(accepted.GRETunnels) != 1 || accepted.GRETunnels[0] != dto.ChainGRETunnel(material) {
		t.Fatal("GRE chain configuration was not accepted")
	}

	files := []string{f.engineConfig, f.hysteriaConfig, storePath}
	saved := make([][]byte, len(files))
	for i, path := range files {
		saved[i], err = os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		name   string
		mutate func(*dto.NodeChain)
	}{
		{"legacy Auto port", func(c *dto.NodeChain) { c.UserCore.Socks.Port = 26000 }},
		{"wrong advertised port", func(c *dto.NodeChain) { c.Socks[0].Port = 26000 }},
		{"Auto direction", func(c *dto.NodeChain) { c.Socks[0].Tag = 0 }},
		{"listener disagrees with both port fields", func(c *dto.NodeChain) {
			c.UserCore.Socks.Port, c.Socks[0].Port = 26000, 26000
		}},
		{"wrong credential", func(c *dto.NodeChain) { c.UserCore.Socks.Password = "different-synthetic" }},
		{"malformed handoff shape", func(c *dto.NodeChain) { c.UserCore.Fragments = json.RawMessage("{}") }},
		{"matching unsafe credential", func(c *dto.NodeChain) {
			c.UserCore.Socks.Password = "unsafe#synthetic"
			c.Config = bytes.ReplaceAll(c.Config, []byte(`"password":"synthetic"`), []byte(`"password":"unsafe#synthetic"`))
		}},
		{"missing handoff", func(c *dto.NodeChain) { c.UserCore = nil }},
		{"competing username", func(c *dto.NodeChain) {
			c.Config = bytes.ReplaceAll(c.Config, []byte(`"password":"synthetic"}]`),
				[]byte(`"password":"synthetic"},{"username":"p0","password":"different-synthetic"}]`))
		}},
		{"non-loopback listener", func(c *dto.NodeChain) {
			c.Config = bytes.ReplaceAll(c.Config, []byte("127.0.0.1"), []byte("198.51.100.2"))
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bad := request()
			bad.Inbounds[0].Port++
			tc.mutate(bad.Chain)
			apply(t, bad, http.StatusConflict)
			if f.engineChecks != 1 || manager.Accepted() != accepted {
				t.Fatal("refused Apply touched the chain engine")
			}
			for i, path := range files {
				current, err := os.ReadFile(path)
				if err != nil || !bytes.Equal(current, saved[i]) {
					t.Fatalf("refused Apply changed fixture file %d", i)
				}
			}
		})
	}
}

func greHysteriaTestMaterial(id wire.GREIdentity) wire.ChainGRETunnel {
	return wire.ChainGRETunnel{LinkID: id.LinkID.String(), Revision: id.Revision, Iface: "gre-l3",
		LocalOuter: "198.51.100.2", RemoteOuter: "198.51.100.3", LocalInnerCIDR: "172.23.197.1/32", RemoteInner: "172.23.197.2", MTU: 1400}
}

func greHysteriaTestRequest(material wire.ChainGRETunnel) dto.ApplyInboundsRequest {
	const user, password = "p0", "synthetic"
	engineDrawing := strings.NewReplacer("26001", "26007", `"username":"synthetic"`, `"username":"p0"`).Replace(greEntryDrawing)
	return dto.ApplyInboundsRequest{
		Inbounds: []dto.InboundDto{{ID: uuid.NewString(), Protocol: dto.ProtocolHysteria, Port: 2443, Config: json.RawMessage("{}")}},
		Chain: &dto.NodeChain{Engine: chain.Engine, Config: json.RawMessage(engineDrawing),
			GRETunnels: []dto.ChainGRETunnel{dto.ChainGRETunnel(material)},
			Socks:      []dto.ChainSocks{{Tag: 7, Port: 26007}}, SocksPassword: password,
			UserCore: &dto.ChainUserCore{Engine: dto.EngineHysteria,
				Socks: &dto.ChainUserCoreSocks{Port: 26007, Username: user, Password: password}}},
	}
}

func applyGREHysteriaTest(t *testing.T, s *Server, body []byte, wantStatus int) {
	t.Helper()
	rr := do(s, http.MethodPost, "/applyInbounds", body, nil)
	if rr.Code != wantStatus {
		t.Fatalf("Apply HTTP status %d, want %d", rr.Code, wantStatus)
	}
	if wantStatus == http.StatusConflict {
		var reply struct{ Error string }
		if json.Unmarshal(rr.Body.Bytes(), &reply) != nil || reply.Error != "GRE_UNVERIFIED" {
			t.Fatal("unexpected refusal code")
		}
	}
}

func TestGREHysteriaHandoffRestartRequiresFreshApply(t *testing.T) {
	t.Setenv("PATH", t.TempDir()) // Keep firewall and service commands unavailable.
	for _, tc := range []struct {
		name   string
		legacy bool
	}{{name: "previously accepted"}, {name: "legacy Auto port", legacy: true}} {
		t.Run(tc.name, func(t *testing.T) {
			storePath := filepath.Join(t.TempDir(), "inbounds.json")
			first := newGREHysteriaApplyServer(t, storePath)
			id := wire.GREIdentity{NodeID: uuid.New(), Generation: uuid.New(), PeerNodeID: uuid.New(), PeerGeneration: uuid.New(),
				LinkID: uuid.New(), AttemptID: uuid.New(), Revision: "7"}
			material := greHysteriaTestMaterial(id)
			req := greHysteriaTestRequest(material)
			firstService, firstAuthority := newGREHysteriaRestartAuthority(t, first.server, id)
			oldBundle, body := greHysteriaRestartProof(t, id, req)
			installGREHysteriaRestartProof(t, firstService, firstAuthority, oldBundle)
			applyGREHysteriaTest(t, first.server, body, http.StatusOK)
			accepted, err := readPushStore(storePath)
			if err != nil || accepted.Chain == nil || accepted.Chain.UserCore == nil ||
				accepted.Chain.UserCore.Socks == nil || accepted.Chain.UserCore.Socks.Port != 26007 ||
				len(accepted.Chain.GRETunnels) != 1 || accepted.Chain.GRETunnels[0] != dto.ChainGRETunnel(material) {
				t.Fatal("valid HTTP Apply did not persist the GRE handoff")
			}
			if err := first.server.cfg.Chain.Apply(t.Context(), nil); err != nil {
				t.Fatal("stop original fixture before restart")
			}
			if tc.legacy {
				// Model the store written by an older agent before the E01 check.
				accepted.Chain.UserCore.Socks.Port = 26000
				if err := writePushStore(storePath, accepted); err != nil {
					t.Fatal(err)
				}
			}
			saved, err := os.ReadFile(storePath)
			if err != nil {
				t.Fatal(err)
			}

			restarted := newGREHysteriaApplyServer(t, storePath)
			newID := id
			newID.Generation, newID.AttemptID = uuid.New(), uuid.New()
			service, authority := newGREHysteriaRestartAuthority(t, restarted.server, newID)
			if err := authority.receive(oldBundle); !errors.Is(err, chain.ErrGREUnverified) {
				t.Fatal("old generation proof was accepted after restart")
			}
			assertClosed := func() {
				t.Helper()
				if restarted.engineChecks != 0 || restarted.server.cfg.Chain.Accepted() != nil {
					t.Fatal("GRE chain reached the engine before an authorized fresh Apply")
				}
				for _, path := range []string{restarted.engineConfig, restarted.hysteriaConfig} {
					if _, err := os.Stat(path); !os.IsNotExist(err) {
						t.Fatal("refusal wrote a restarted engine config")
					}
				}
				now, err := os.ReadFile(storePath)
				if err != nil || !bytes.Equal(now, saved) {
					t.Fatal("refusal changed the persisted Apply")
				}
			}
			restarted.server.restoreFromStore(t.Context())
			assertClosed()

			// Even current-generation evidence for these exact request bytes
			// does not give a disk restore the authenticated HTTP body digest.
			savedBundle, savedBody := greHysteriaRestartProof(t, newID, accepted)
			installGREHysteriaRestartProof(t, service, authority, savedBundle)
			if _, err := authority.AuthorizeDrawing(t.Context(), sha256.Sum256(savedBody)); err != nil {
				t.Fatal("fixture did not provision the saved drawing")
			}
			restarted.server.restoreFromStore(t.Context())
			assertClosed()
			if tc.legacy {
				applyGREHysteriaTest(t, restarted.server, savedBody, http.StatusConflict)
				assertClosed()
			}

			newID.Revision, newID.AttemptID = "8", uuid.New()
			corrected := greHysteriaTestRequest(greHysteriaTestMaterial(newID))
			corrected.Inbounds[0].ID = accepted.Inbounds[0].ID
			fresh, freshBody := greHysteriaRestartProof(t, newID, corrected)
			applyGREHysteriaTest(t, restarted.server, freshBody, http.StatusConflict)
			assertClosed()
			installGREHysteriaRestartProof(t, service, authority, fresh)
			applyGREHysteriaTest(t, restarted.server, freshBody, http.StatusOK)
			if restarted.engineChecks != 1 || !restarted.server.cfg.Chain.Active() {
				t.Fatal("fresh authorized Apply did not start the fixture chain")
			}
			yaml, err := os.ReadFile(restarted.hysteriaConfig)
			if err != nil || !bytes.Contains(yaml, []byte("      addr: 127.0.0.1:26007\n")) ||
				bytes.Contains(yaml, []byte("      addr: 127.0.0.1:26000\n")) {
				t.Fatal("fresh Apply did not restore the correct Hysteria handoff")
			}
			final, err := readPushStore(storePath)
			if err != nil || final.Chain == nil || final.Chain.UserCore == nil ||
				final.Chain.UserCore.Socks == nil || final.Chain.UserCore.Socks.Port != 26007 ||
				len(final.Chain.GRETunnels) != 1 || final.Chain.GRETunnels[0].Revision != newID.Revision {
				t.Fatal("restarted server did not persist the fresh revision")
			}
		})
	}
}

type greHysteriaRestartCoordinator struct {
	*greControlFake
	identity wire.GREIdentity
}

func (c *greHysteriaRestartCoordinator) VerifyActivated(_ context.Context, attempt uuid.UUID, revision uint64) error {
	if attempt != c.identity.AttemptID || revision != greRevision(c.identity.Revision) {
		return chain.ErrGREUnverified
	}
	return nil
}

func newGREHysteriaRestartAuthority(t *testing.T, server *Server, id wire.GREIdentity) (*greIntentService, *greProofAuthority) {
	t.Helper()
	boot := wire.GREGeneration{NodeID: id.NodeID, Generation: id.Generation}
	service := &greIntentService{boot: boot, clock: time.Now, byLink: make(map[uuid.UUID]registeredGREIntent)}
	authority := NewGREProofAuthority().(*greProofAuthority)
	if err := authority.attach(boot); err != nil {
		t.Fatal(err)
	}
	server.greAuthorize = service.authorizeDrawing(authority)
	return service, authority
}

func greHysteriaRestartProof(t *testing.T, id wire.GREIdentity, req dto.ApplyInboundsRequest) (wire.GREProofBundle, []byte) {
	t.Helper()
	body := greSmokeJSON(t, req)
	digest := sha256.Sum256(body)
	deadline := time.Now().UTC().Add(25 * time.Second)
	intent := wire.GREAdmittedIntent{GREIdentity: id, Material: wire.ChainGRETunnel(req.Chain.GRETunnels[0]), ValidUntil: deadline}
	return wire.GREProofBundle{NodeID: id.NodeID, Generation: id.Generation, Intents: []wire.GREIntentProof{{Intent: intent}},
		Drawing: &wire.GREDrawingProof{SHA256: hex.EncodeToString(digest[:]), ValidUntil: deadline, Links: []wire.GREDrawingLinkProof{
			{Target: id, Peer: wire.GREACK{GREIdentity: greOtherEnd(id), Phase: wire.GREActivated, ExpiresAt: &deadline}},
		}}}, body
}

func installGREHysteriaRestartProof(t *testing.T, service *greIntentService, authority *greProofAuthority, bundle wire.GREProofBundle) {
	t.Helper()
	if err := authority.receive(bundle); err != nil {
		t.Fatalf("fixture proof refused: %v", err)
	}
	intent := bundle.Intents[0].Intent
	if _, err := authority.Admit(t.Context(), intent); err != nil {
		t.Fatalf("fixture intent refused: %v", err)
	}
	// Model a live kernel activation without touching interfaces or routes.
	coordinator := &greHysteriaRestartCoordinator{greControlFake: &greControlFake{}, identity: intent.GREIdentity}
	service.byLink[intent.LinkID] = registeredGREIntent{wire: intent, link: greControlLink{
		coordinator: coordinator, intent: chain.GREAttempt{Revision: greRevision(intent.Revision)},
	}}
}
