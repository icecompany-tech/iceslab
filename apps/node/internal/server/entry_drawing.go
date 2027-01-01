package server

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"maps"
	"strconv"
	"strings"

	"github.com/icecompany-tech/iceslab/apps/node/internal/core"
	"github.com/icecompany-tech/iceslab/apps/node/internal/dto"
)

type entryDrawing struct {
	Mode         string            `json:"mode"`
	BaseDigest   string            `json:"baseDigest"`
	RoutingRules []json.RawMessage `json:"routingRules"`
	Policy       json.RawMessage   `json:"policy"`
}

// The high-water mark stays in the accepted push even after handback.
// Phase pending stores the complete checked candidate for recovery after a crash.
type entryFence struct {
	Generation  int64  `json:"generation"`
	UserID      string `json:"userId"`
	Revision    int64  `json:"revision"`
	Request     string `json:"request"`
	Phase       string `json:"phase"`
	Watched     bool   `json:"watched,omitempty"`
	Interrupted bool   `json:"interrupted,omitempty"`
}

func (f *entryFence) valid() bool {
	if f == nil {
		return true
	}
	return f.Generation > 0 && f.Revision >= f.Generation && revisionUserID.MatchString(f.UserID) && validEntryHash(f.Request) && (f.Phase == "released" || f.Phase == "pending" || f.Phase == "active")
}

type entryRouter interface {
	core.CoreAdapter
	ServesEntryVLESS([]string) bool
	EntryDrawingProof(json.RawMessage, json.RawMessage, bool) (string, string, bool)
	ApplyEntryDrawing(context.Context, json.RawMessage, json.RawMessage, func() error) error
}

func entryDigest(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		return ""
	}
	var value any
	d := json.NewDecoder(bytes.NewReader(b))
	d.UseNumber()
	if d.Decode(&value) != nil {
		return ""
	}
	b, err = json.Marshal(value)
	if err != nil {
		return ""
	}
	hash := sha256.Sum256(b)
	return hex.EncodeToString(hash[:])
}

func entryObject(raw json.RawMessage) (map[string]json.RawMessage, error) {
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(raw, &obj); err != nil || obj == nil {
		return nil, errors.New("missing entry object")
	}
	return obj, nil
}

func (d entryDrawing) trapTags() map[string]bool {
	if len(d.RoutingRules) == 0 {
		return nil
	}
	var trap map[string]json.RawMessage
	if json.Unmarshal(d.RoutingRules[len(d.RoutingRules)-1], &trap) != nil || len(trap) != 3 {
		return nil
	}
	var tagList, kind, target string
	if json.Unmarshal(trap["type"], &kind) != nil || kind != "field" || json.Unmarshal(trap["outboundTag"], &target) != nil || target != "blocked" || json.Unmarshal(trap["vlessRoute"], &tagList) != nil {
		return nil
	}
	covered := map[string]bool{}
	for _, tag := range strings.Split(tagList, ",") {
		n, err := strconv.ParseUint(tag, 10, 16)
		if err != nil || strconv.FormatUint(n, 10) != tag {
			return nil
		}
		covered[tag] = true
	}
	return covered
}

// A full push may change the geometry, but cannot turn a previously
// closed route value into an unrestricted profile while still serving
// VLESS. Complete listener retirement must remain possible.
func preservesEntryTags(previous, next dto.ApplyInboundsRequest) bool {
	if !servesVLESS(previous) || !servesVLESS(next) {
		return true
	}
	before := pushDrawing(previous)
	old := before.trapTags()
	requireBlock := before.blocksQUIC()
	if len(old) == 0 && !requireBlock {
		return true
	}
	after := pushDrawing(next)
	if requireBlock && (len(after.RoutingRules) == 0 || !isGlobalQUICBlock(after.RoutingRules[0])) {
		return false
	}
	current := after.trapTags()
	for tag := range old {
		if !current[tag] {
			return false
		}
	}
	return true
}

func servesVLESS(req dto.ApplyInboundsRequest) bool {
	for _, in := range req.Inbounds {
		if in.Protocol != "xray" || in.ResolvedEngine() != dto.EngineXray {
			continue
		}
		var cfg struct{ Subprotocol string }
		if json.Unmarshal(in.Config, &cfg) != nil {
			return true
		}
		switch cfg.Subprotocol {
		case "vmess", "trojan", "socks", "http":
			continue
		default:
			return true
		}
	}
	return false
}

func entryTagsForPush(req dto.ApplyInboundsRequest) map[string]bool {
	return pushDrawing(req).trapTags()
}

func pushDrawing(req dto.ApplyInboundsRequest) entryDrawing {
	mode := dto.PolicyDrawingLegacy
	if req.Chain != nil {
		mode = dto.PolicyDrawingHandover
	}
	d, _, err := drawingFromStore(storeFile{ApplyInboundsRequest: req}, "xray@xray", mode)
	if err != nil {
		return entryDrawing{}
	}
	return d
}

// The global UDP/443 block belongs to the entry, not to an individual
// grant. Preserve it across owner handback and across drawing modes.
func (d entryDrawing) blocksQUIC() bool {
	for _, raw := range d.RoutingRules {
		if isGlobalQUICBlock(raw) {
			return true
		}
	}
	return false
}

// Older full drawings may encode port 443 as a string and block both
// networks together. A domain, IP or principal qualifier is not global.
func isGlobalQUICBlock(raw json.RawMessage) bool {
	fields, err := entryObject(raw)
	if err != nil || string(fields["type"]) != `"field"` || string(fields["outboundTag"]) != `"blocked"` {
		return false
	}
	switch string(fields["port"]) {
	case "443", `"443"`:
	default:
		return false
	}
	if _, specified := fields["network"]; !specified {
		return len(fields) == 3
	}
	switch string(fields["network"]) {
	case `"udp"`, `"tcp,udp"`, `"udp,tcp"`:
		return len(fields) == 4
	default:
		return false
	}
}

// The narrow writer accepts the renderer's closed v4 gate. A granting rule
// names a finite set of users and routes. Its final trap must cover the
// previous route values as well: an old profile must not fall through when
// an ordinal disappears from a new panel snapshot.
func (d entryDrawing) closes(previous entryDrawing) bool {
	covered := d.trapTags()
	if len(covered) == 0 {
		return false
	}
	checkTags := func(list string) bool {
		for _, tag := range strings.Split(list, ",") {
			if !covered[tag] {
				return false
			}
		}
		return true
	}
	type gateRule struct {
		Type        string
		VlessRoute  string
		User        []string
		OutboundTag string
		Network     string
		Port        json.RawMessage
	}
	// Membership updates may introduce the global QUIC block, but cannot
	// narrow it, drop it or put a granting rule ahead of it. Older entries
	// with no such rule still accept ordinary membership changes.
	requireBlock := previous.blocksQUIC()
	for _, raw := range previous.RoutingRules {
		var old struct{ VlessRoute string }
		if json.Unmarshal(raw, &old) != nil || old.VlessRoute != "" && !checkTags(old.VlessRoute) {
			return false
		}
	}
	for i, raw := range d.RoutingRules[:len(d.RoutingRules)-1] {
		var r gateRule
		if err := json.Unmarshal(raw, &r); err != nil || r.Type != "field" {
			return false
		}
		if r.VlessRoute == "" {
			if i != 0 || r.Network != "udp" || string(r.Port) != "443" || !isGlobalQUICBlock(raw) {
				return false
			}
			requireBlock = false
		} else {
			if !checkTags(r.VlessRoute) || len(r.User) == 0 {
				return false
			}
			for _, user := range r.User {
				if !revisionUserID.MatchString(user) {
					return false
				}
			}
		}
	}
	return !requireBlock
}

type entryView struct {
	st        storeFile
	engine    entryRouter
	drawing   entryDrawing
	fragments json.RawMessage
	state     string
}

func entryGeometry(mode string, fr map[string]json.RawMessage, chain *dto.NodeChain) string {
	fr = maps.Clone(fr)
	delete(fr, "routingRules")
	var shape *dto.NodeChain
	if chain != nil {
		c := *chain
		c.UserCore = nil
		shape = &c
	}
	return entryDigest(map[string]any{"mode": mode, "fragments": fr, "chain": shape})
}

func drawingFromStore(st storeFile, key, mode string) (entryDrawing, json.RawMessage, error) {
	var raw json.RawMessage
	switch mode {
	case dto.PolicyDrawingLegacy:
		if st.Chain != nil || st.Cascade == nil || st.Cascade.Engine != "xray" {
			return entryDrawing{}, nil, errors.New("no legacy entry")
		}
		raw = st.Cascade.Fragments
	case dto.PolicyDrawingHandover:
		if st.Chain == nil || st.Chain.UserCore == nil || st.Chain.UserCore.Engine != "xray" {
			return entryDrawing{}, nil, errors.New("no handover entry")
		}
		var err error
		raw, err = st.Chain.UserCore.Payload()
		if err != nil {
			return entryDrawing{}, nil, err
		}
	default:
		return entryDrawing{}, nil, errors.New("unknown drawing mode")
	}
	obj, err := entryObject(raw)
	if err != nil {
		return entryDrawing{}, nil, err
	}
	d := entryDrawing{Mode: mode, BaseDigest: entryGeometry(mode, obj, st.Chain), Policy: blockFor(key, st.Policy, st.PolicyByCore)}
	if len(d.Policy) == 0 {
		d.Policy = json.RawMessage("null")
	}
	if err := json.Unmarshal(obj["routingRules"], &d.RoutingRules); err != nil || len(d.RoutingRules) == 0 {
		return entryDrawing{}, nil, errors.New("no routed entry")
	}
	var hasDirection bool
	for _, rule := range d.RoutingRules {
		var r struct {
			Tag string `json:"vlessRoute"`
		}
		if json.Unmarshal(rule, &r) == nil && r.Tag != "" {
			hasDirection = true
			break
		}
	}
	if !hasDirection {
		return entryDrawing{}, nil, errors.New("no v4 direction at this entry")
	}
	return d, raw, nil
}

func (s *Server) entryView() (*entryView, error) {
	st, err := readStored(s.cfg.InboundsStorePath)
	if err != nil {
		return nil, err
	}
	if !st.Entry.valid() || s.revisions == nil {
		return nil, errors.New("invalid entry state")
	}
	var engine entryRouter
	for _, a := range s.cfg.Adapters {
		if a.Name() != "xray" || a.Engine() != "xray" || core.IsAbsent(a) {
			continue
		}
		router, ok := a.(entryRouter)
		if !ok || engine != nil {
			return nil, errors.New("ambiguous Xray adapter")
		}
		engine = router
	}
	if engine == nil {
		return nil, errors.New("no Xray entry")
	}
	mode := dto.PolicyDrawingLegacy
	if st.Chain != nil {
		mode = dto.PolicyDrawingHandover
		if s.cfg.Chain == nil {
			return nil, errors.New("chain unavailable")
		}
		status := s.cfg.Chain.Status()
		accepted := s.cfg.Chain.Accepted()
		if status == nil || !status.Running || accepted == nil {
			return nil, errors.New("chain not ready")
		}
		wanted, running := *st.Chain, *accepted
		wanted.UserCore, running.UserCore = nil, nil
		if entryDigest(wanted) != entryDigest(running) {
			return nil, errors.New("chain geometry mismatch")
		}
	} else if s.cfg.Chain != nil && s.cfg.Chain.Active() {
		return nil, errors.New("unexpected active chain")
	}
	d, raw, err := drawingFromStore(st, coreKey(engine), mode)
	if err != nil {
		return nil, err
	}
	pending := st.Entry != nil && st.Entry.Phase == "pending"
	actual, proof, ok := engine.EntryDrawingProof(raw, d.Policy, pending)
	if !ok || actual != mode {
		return nil, errors.New("saved entry does not match active router")
	}
	served := false
	for _, a := range s.accepted {
		if a == engine {
			served = true
		} else if _, applies := a.(core.PolicyReceiver); applies {
			return nil, errors.New("another serving core applies node policy")
		}
	}
	if !served {
		return nil, errors.New("no accepted Xray inbound")
	}
	state := entryDigest(map[string]any{"process": s.revisions.epoch, "push": st, "router": proof})
	return &entryView{st, engine, d, raw, state}, nil
}

func (v *entryView) candidate(d entryDrawing) (storeFile, json.RawMessage, error) {
	obj, err := entryObject(v.fragments)
	if err != nil {
		return storeFile{}, nil, err
	}
	obj["routingRules"], err = json.Marshal(d.RoutingRules)
	if err != nil {
		return storeFile{}, nil, err
	}
	raw, err := json.Marshal(obj)
	if err != nil {
		return storeFile{}, nil, err
	}
	next := v.st
	if d.Mode == dto.PolicyDrawingHandover {
		chain := *next.Chain
		uc := *chain.UserCore
		uc.Fragments = raw
		chain.UserCore = &uc
		next.Chain = &chain
	} else {
		c := *next.Cascade
		c.Fragments = raw
		next.Cascade = &c
	}
	next.PolicyByCore = maps.Clone(next.PolicyByCore)
	if next.PolicyByCore == nil {
		next.PolicyByCore = make(map[string]json.RawMessage)
	}
	next.PolicyByCore[coreKey(v.engine)] = d.Policy
	return next, raw, nil
}
