package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/node/internal/chain"
	"github.com/icecompany-tech/iceslab/apps/node/internal/dto"
	wire "github.com/icecompany-tech/iceslab/apps/node/internal/grewire"
)

// resolveGRE must authorize the exact allocation before returning a link
// coordinator and an authenticated source of the other end's proofs. It may
// construct a coordinator but must not apply the intent to the host.
type resolveGRE func(context.Context, wire.GREAdmittedIntent, int, chain.GRESpec) (greAdmission, error)

type greAdmission struct {
	coordinator greControlCoordinator
	confirm     chain.GREPeerConfirm
	// withdraws is the last revision being fenced off, verified by the
	// authoritative resolver. It is never taken from the request body.
	withdraws uint64
}

type registeredGREIntent struct {
	wire      wire.GREAdmittedIntent
	slot      int
	link      greControlLink
	withdraws uint64
	removed   bool
	drawing   [32]byte
}

type greIntentService struct {
	boot          wire.GREGeneration
	resolve       resolveGRE
	clock         func() time.Time
	mu            sync.Mutex
	commands      sync.Mutex
	byLink        map[uuid.UUID]registeredGREIntent
	staged        map[uuid.UUID]registeredGREIntent
	bySlot        map[int]uuid.UUID
	runtime       *chain.Manager
	authority     *greProofAuthority
	multiProtocol bool
}

// installGREEndpoints is for startup assembly before routes are published.
// Production leaves it uncalled while the external GRE data plane is closed.
func (s *Server) installGREEndpoints(resolve resolveGRE) error {
	return s.installGREEndpointsWithClock(resolve, time.Now)
}

func (s *Server) installGREEndpointsWithClock(resolve resolveGRE, clock func() time.Time) error {
	if resolve == nil || s.cfg.Payload == nil || s.greControl != nil {
		return chain.ErrGREUnsupported
	}
	node, err := uuid.Parse(s.cfg.Payload.NodeID)
	if err != nil || node == uuid.Nil {
		return chain.ErrGREInvalid
	}
	generation, err := uuid.NewRandom()
	if err != nil {
		return err
	}
	service := &greIntentService{boot: wire.GREGeneration{NodeID: node, Generation: generation}, resolve: resolve, clock: clock,
		byLink: make(map[uuid.UUID]registeredGREIntent), staged: make(map[uuid.UUID]registeredGREIntent),
		bySlot: make(map[int]uuid.UUID), runtime: s.cfg.Chain}
	guard := func(method string, handle http.HandlerFunc) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			if r.Method != method {
				w.Header().Set("Allow", method)
				writeError(w, http.StatusMethodNotAllowed, "METHOD_NOT_ALLOWED", "wrong request method")
				return
			}
			if !pinnedPanelClient(r, s.cfg.Payload.PanelClientFingerprint) {
				writeError(w, http.StatusUnauthorized, "GRE_UNAUTHORIZED", "panel mTLS identity required")
				return
			}
			handle(w, r)
		}
	}
	mux := http.NewServeMux()
	mux.HandleFunc(wire.GREGenerationPath, guard(http.MethodGet, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusOK, service.boot)
	}))
	mux.Handle(wire.GREIntentPath, service.serialize(http.HandlerFunc(guard(http.MethodPost, service.handleIntent))))
	mux.Handle(wire.GREControlPath, service.serialize(s.greControlHandlerWithClock(service.admitted, clock)))
	if s.cfg.GRE != nil {
		service.multiProtocol = s.cfg.GRE.compatible && s.cfg.GRE.multiProtocol
		if authority, ok := s.cfg.GRE.Authority.(*greProofAuthority); ok {
			if err := authority.attach(service.boot); err != nil {
				return err
			}
			service.authority = authority
			mux.HandleFunc(wire.GREProofPath, guard(http.MethodPost, authority.handleProof))
		}
		if authority, ok := s.cfg.GRE.Authority.(GREApplyAuthority); ok {
			s.greAuthorize = service.authorizeDrawing(authority)
			s.greRetired = service.retiredDrawing
		}
	}
	s.greControl = mux
	return nil
}

func (s *greIntentService) handleIntent(w http.ResponseWriter, r *http.Request) {
	body := http.MaxBytesReader(w, r.Body, 4096)
	defer body.Close()
	intent, attempt, slot, err := decodeGREIntent(body)
	if err != nil {
		writeError(w, http.StatusBadRequest, "GRE_INVALID", "invalid GRE intent")
		return
	}
	if intent.NodeID != s.boot.NodeID {
		writeError(w, http.StatusForbidden, "GRE_IDENTITY_MISMATCH", "wrong target agent")
		return
	}
	if intent.Generation != s.boot.Generation {
		writeError(w, http.StatusConflict, "GRE_STALE", "agent generation changed")
		return
	}
	now := s.clock()
	if !now.Before(attempt.ValidUntil) || attempt.ValidUntil.After(now.Add(wire.GREProofLifetime)) {
		writeError(w, http.StatusConflict, "GRE_STALE", "GRE attempt expired or invalid")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), attempt.ValidUntil.Sub(now))
	defer cancel()
	if err := s.register(ctx, intent, attempt, slot); err != nil {
		writeError(w, http.StatusConflict, "GRE_NOT_ADMITTED", "GRE intent refused")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *greIntentService) check(intent wire.GREAdmittedIntent, attempt chain.GREAttempt, slot int) (registeredGREIntent, bool, error) {
	if owner := s.bySlot[slot]; owner != uuid.Nil && owner != intent.LinkID {
		return registeredGREIntent{}, false, chain.ErrGREConflict
	}
	current, exists := s.byLink[intent.LinkID]
	candidate := s.staged[intent.LinkID]
	if candidate.wire.Predecessor != nil && intent.GREIdentity != current.wire.GREIdentity &&
		(attempt.Revision <= candidate.link.intent.Revision || (!intent.RemoveOnly && s.clock().Before(candidate.wire.ValidUntil))) {
		return current, false, chain.ErrGREStale
	}
	if !exists {
		return current, false, nil
	}
	if current.slot != slot || current.link.intent.Revision > attempt.Revision ||
		current.wire.RemoveOnly && !intent.RemoveOnly && current.wire.AttemptID == intent.AttemptID {
		return current, false, chain.ErrGREConflict
	}
	if current.link.intent.Revision == attempt.Revision {
		if sameGREIntent(current.wire, intent) {
			return current, true, nil
		}
		renewal := current.wire
		renewal.ValidUntil = intent.ValidUntil
		if !current.wire.RemoveOnly || !sameGREIntent(renewal, intent) {
			return current, false, chain.ErrGREConflict
		}
		return current, !intent.ValidUntil.After(current.wire.ValidUntil), nil
	}
	return current, false, nil
}

func (s *greIntentService) register(ctx context.Context, intent wire.GREAdmittedIntent, attempt chain.GREAttempt, slot int) error {
	if intent.Predecessor != nil {
		return s.registerRenewal(ctx, intent, attempt, slot)
	}
	s.mu.Lock()
	_, replay, err := s.check(intent, attempt, slot)
	s.mu.Unlock()
	if err != nil || replay {
		return err
	}
	grant, err := s.resolve(ctx, intent, slot, attempt.Spec)
	if err != nil {
		return err
	}
	if grant.coordinator == nil || grant.coordinator.Generation() != s.boot.Generation {
		return chain.ErrGREUnsupported
	}
	if intent.RemoveOnly != (grant.withdraws != 0) ||
		intent.RemoveOnly && attempt.Revision <= grant.withdraws || !intent.RemoveOnly && grant.confirm == nil {
		return chain.ErrGREConflict
	}
	link := greControlLink{coordinator: grant.coordinator, intent: attempt, confirm: grant.confirm, removeOnly: intent.RemoveOnly}
	s.mu.Lock()
	defer s.mu.Unlock()
	previous, replay, err := s.check(intent, attempt, slot)
	if err != nil || replay {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if previous.link.coordinator != nil {
		// The selector and durable manager must survive changes of revision.
		if previous.link.intent.Revision == attempt.Revision && previous.withdraws != grant.withdraws ||
			intent.RemoveOnly && !previous.wire.RemoveOnly && previous.link.intent.Revision > grant.withdraws {
			return chain.ErrGREConflict
		}
		link.coordinator = previous.link.coordinator
	}
	s.bySlot[slot] = intent.LinkID
	delete(s.staged, intent.LinkID)
	s.byLink[intent.LinkID] = registeredGREIntent{wire: intent, slot: slot, link: link, withdraws: grant.withdraws,
		removed: previous.removed && previous.wire.GREIdentity == intent.GREIdentity}
	return nil
}

func (s *greIntentService) admitted(_ context.Context, cmd greControlCommand) (greControlLink, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	intent, ok := s.byLink[cmd.LinkID]
	if !ok || intent.wire.GREIdentity != cmd.GREIdentity {
		intent, ok = s.staged[cmd.LinkID]
		if !ok || intent.wire.GREIdentity != cmd.GREIdentity {
			return greControlLink{}, chain.ErrGREStale
		}
	}
	link := intent.link
	if intent.wire.Predecessor != nil {
		link.renew = func(ctx context.Context, cmd greControlCommand) (chain.GREProof, error) {
			return s.applyRenewal(ctx, intent, cmd)
		}
	}
	if intent.wire.RemoveOnly {
		link.removed = func() {
			s.mu.Lock()
			defer s.mu.Unlock()
			current, found := s.byLink[cmd.LinkID]
			if found && current.wire.RemoveOnly && current.wire.GREIdentity == cmd.GREIdentity {
				current.removed = true
				s.byLink[cmd.LinkID] = current
			}
		}
	}
	return link, nil
}

func (s *greIntentService) retiredDrawing(legs []dto.ChainGRETunnel) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, leg := range legs {
		id, err := uuid.Parse(leg.LinkID)
		revision, revErr := strconv.ParseUint(leg.Revision, 10, 63)
		withdrawal, found := s.byLink[id]
		original := wire.ChainGRETunnel(leg)
		original.Revision = withdrawal.wire.Material.Revision
		if err != nil || revErr != nil || !found || !withdrawal.wire.RemoveOnly || !withdrawal.removed ||
			withdrawal.withdraws < revision || withdrawal.link.intent.Revision <= revision || original != withdrawal.wire.Material {
			return false
		}
	}
	return true
}

func readGREObject(r io.Reader, keys ...string) (map[string]json.RawMessage, error) {
	invalid := errors.New("invalid GRE object")
	d := json.NewDecoder(r)
	if token, err := d.Token(); err != nil || token != json.Delim('{') {
		return nil, invalid
	}
	fields := make(map[string]json.RawMessage, len(keys))
	for d.More() {
		token, err := d.Token()
		key, ok := token.(string)
		if err != nil || !ok || len(fields) == len(keys) || fields[key] != nil {
			return nil, invalid
		}
		var v json.RawMessage
		if err := d.Decode(&v); err != nil || bytes.Equal(v, []byte("null")) {
			return nil, invalid
		}
		fields[key] = v
	}
	if _, err := d.Token(); err != nil || d.Decode(new(json.RawMessage)) != io.EOF {
		return nil, invalid
	}
	for _, key := range keys {
		if _, optional := strings.CutPrefix(key, "?"); !optional && fields[key] == nil {
			return nil, invalid
		}
	}
	for key := range fields {
		if !slices.Contains(keys, key) && !slices.Contains(keys, "?"+key) {
			return nil, invalid
		}
	}
	return fields, nil
}

func decodeGREIntent(r io.Reader) (wire.GREAdmittedIntent, chain.GREAttempt, int, error) {
	var intent wire.GREAdmittedIntent
	var attempt chain.GREAttempt
	fields, err := readGREObject(r, "linkId", "revision", "attemptId", "nodeId", "peerNodeId", "generation", "peerGeneration", "validUntil", "material", "?removeOnly", "?predecessor")
	if err != nil {
		return intent, attempt, 0, err
	}
	var revision uint64
	intent.GREIdentity, revision, err = decodeGREIdentity(fields)
	if err != nil {
		return intent, attempt, 0, err
	}
	var until string
	if json.Unmarshal(fields["validUntil"], &until) != nil || (!strings.HasSuffix(until, "Z") && !strings.HasSuffix(until, "+00:00")) {
		return intent, attempt, 0, chain.ErrGREInvalid
	}
	intent.ValidUntil, err = time.Parse(time.RFC3339Nano, until)
	if err != nil {
		return intent, attempt, 0, chain.ErrGREInvalid
	}
	intent.ValidUntil = intent.ValidUntil.UTC()
	if value := fields["removeOnly"]; value != nil && json.Unmarshal(value, &intent.RemoveOnly) != nil {
		return intent, attempt, 0, chain.ErrGREInvalid
	}
	if raw := fields["predecessor"]; raw != nil {
		previous, err := decodeGREPredecessor(raw)
		if err != nil || intent.RemoveOnly || greRevision(previous.Revision) >= revision || previous.AttemptID == intent.AttemptID {
			return intent, attempt, 0, chain.ErrGREInvalid
		}
		intent.Predecessor = &previous
	}
	if _, err := readGREObject(bytes.NewReader(fields["material"]), "linkId", "revision", "iface", "localOuter", "remoteOuter", "localInnerCidr", "remoteInner", "mtu"); err != nil ||
		json.Unmarshal(fields["material"], &intent.Material) != nil || intent.Material.LinkID != intent.LinkID.String() || intent.Material.Revision != intent.Revision {
		return intent, attempt, 0, chain.ErrGREInvalid
	}
	spec, slot, err := greMaterial(intent.LinkID, intent.Material)
	if err != nil {
		return intent, attempt, 0, err
	}
	attempt = chain.GREAttempt{ID: intent.AttemptID, Revision: revision, LocalNode: intent.NodeID, PeerNode: intent.PeerNodeID,
		PeerGeneration: intent.PeerGeneration, Spec: spec, ValidUntil: intent.ValidUntil}
	return intent, attempt, slot, nil
}

func decodeGREIdentity(fields map[string]json.RawMessage) (wire.GREIdentity, uint64, error) {
	var id wire.GREIdentity
	for _, field := range []struct {
		key string
		id  *uuid.UUID
	}{
		{"linkId", &id.LinkID}, {"attemptId", &id.AttemptID}, {"nodeId", &id.NodeID},
		{"peerNodeId", &id.PeerNodeID}, {"generation", &id.Generation}, {"peerGeneration", &id.PeerGeneration},
	} {
		var value string
		if err := json.Unmarshal(fields[field.key], &value); err != nil {
			return id, 0, chain.ErrGREInvalid
		}
		parsed, err := uuid.Parse(value)
		if err != nil || parsed == uuid.Nil || parsed.String() != value {
			return id, 0, chain.ErrGREInvalid
		}
		*field.id = parsed
	}
	if json.Unmarshal(fields["revision"], &id.Revision) != nil || id.NodeID == id.PeerNodeID || id.Generation == id.PeerGeneration {
		return id, 0, chain.ErrGREInvalid
	}
	revision, err := strconv.ParseUint(id.Revision, 10, 63)
	if err != nil || revision == 0 || strconv.FormatUint(revision, 10) != id.Revision {
		return id, 0, chain.ErrGREInvalid
	}
	return id, revision, nil
}

func greMaterial(link uuid.UUID, m wire.ChainGRETunnel) (chain.GRESpec, int, error) {
	text, prefix := strings.CutPrefix(m.Iface, "gre-l")
	slot, err := strconv.Atoi(text)
	if !prefix || err != nil || slot < 1 || slot > 4095 || strconv.Itoa(slot) != text {
		return chain.GRESpec{}, 0, chain.ErrGREInvalid
	}
	local, errLocal := netip.ParsePrefix(m.LocalInnerCIDR)
	peer, errPeer := netip.ParseAddr(m.RemoteInner)
	outerLocal, errOL := netip.ParseAddr(m.LocalOuter)
	outerPeer, errOP := netip.ParseAddr(m.RemoteOuter)
	if errLocal != nil || errPeer != nil || errOL != nil || errOP != nil || local.Bits() != 32 {
		return chain.GRESpec{}, 0, chain.ErrGREInvalid
	}
	spec := chain.GRESpec{LinkID: link, OuterLocal: outerLocal, OuterPeer: outerPeer, InnerLocal: local.Addr(), InnerPeer: peer, MTU: m.MTU}
	return spec, slot, spec.Validate()
}
