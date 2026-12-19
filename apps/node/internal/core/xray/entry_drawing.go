package xray

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"reflect"

	"github.com/icecompany-tech/iceslab/apps/node/internal/dto"
)

// These are precisely the sections which define the path traffic takes.
// Per-user admission can update inbounds without changing this projection.
func entryRouterHash(blob []byte) ([32]byte, error) {
	var sections struct {
		Routing     json.RawMessage
		Outbounds   json.RawMessage
		Observatory json.RawMessage
	}
	if err := json.Unmarshal(blob, &sections); err != nil || len(sections.Routing) == 0 || len(sections.Outbounds) == 0 {
		return [32]byte{}, errors.New("incomplete Xray router")
	}
	b, err := json.Marshal(sections)
	return sha256.Sum256(b), err
}

func (a *Adapter) ServesEntryVLESS(ids []string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	for _, id := range ids {
		in, ok := a.inbounds[id]
		if !ok || in.Subprotocol != "" && in.Subprotocol != "vless" {
			return false
		}
	}
	return len(ids) > 0
}

func parseEntryParts(raw, policy json.RawMessage) (*CascadeFragments, []dto.NodePolicyRule, error) {
	var f CascadeFragments
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&f); err != nil {
		return nil, nil, errors.New("unsupported Xray fragments")
	}
	var p dto.NodePolicy
	if len(policy) != 0 {
		decoder = json.NewDecoder(bytes.NewReader(policy))
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&p); err != nil {
			return nil, nil, errors.New("unsupported Xray node policy")
		}
	}
	return &f, p.Rules, nil
}

func sameEntryFragments(left, right *CascadeFragments, geometryOnly bool) bool {
	if left == nil || right == nil {
		return false
	}
	a, b := *left, *right
	if geometryOnly {
		a.RoutingRules, b.RoutingRules = nil, nil
	}
	x, _ := json.Marshal(a)
	y, _ := json.Marshal(b)
	var v, w any
	d := json.NewDecoder(bytes.NewReader(x))
	d.UseNumber()
	e := json.NewDecoder(bytes.NewReader(y))
	e.UseNumber()
	return d.Decode(&v) == nil && e.Decode(&w) == nil && reflect.DeepEqual(v, w)
}

// EntryDrawingProof compares the persisted push with the last successful
// routing application, the running process, and its on-disk configuration.
// A staged transition may retain the previous rules on the same geometry.
func (a *Adapter) EntryDrawingProof(raw, policy json.RawMessage, pending bool) (string, string, bool) {
	f, p, err := parseEntryParts(raw, policy)
	if err != nil {
		return "", "", false
	}
	a.restartMu.Lock()
	defer a.restartMu.Unlock()
	a.mu.Lock()
	active, ap, hash, report, path := a.appliedEntry, a.appliedEntryPolicy, a.appliedRouter, a.policyDrawn, a.cfg.ConfigPath
	ready := a.cfg.BinaryPath != "" && a.proc != nil && a.proc.Running() && report != nil
	a.mu.Unlock()
	if !ready || !sameEntryFragments(active, f, true) || !pending && (!sameEntryFragments(active, f, false) || !policyEqual(ap, p)) {
		return "", "", false
	}
	mode := cascadeDrawingOf(active)
	if mode == dto.PolicyDrawingNone || report.Drawing != mode || len(report.NotDrawn) != 0 {
		return "", "", false
	}
	blob, err := os.ReadFile(path)
	if err != nil {
		return "", "", false
	}
	saved, err := entryRouterHash(blob)
	if err != nil || saved != hash {
		return "", "", false
	}
	return mode, hex.EncodeToString(hash[:]), true
}

// ApplyEntryDrawing validates the complete candidate before the durable stage.
// The stage and the actual application share restartMu with all other renders.
func (a *Adapter) ApplyEntryDrawing(ctx context.Context, raw, policy json.RawMessage, stage func() error) error {
	f, p, err := parseEntryParts(raw, policy)
	if err != nil {
		return err
	}
	if kept, lost := fitCascadeExits(p, f); len(lost) != 0 || !policyEqual(kept, p) {
		return errors.New("entry policy cannot be drawn")
	}
	a.restartMu.Lock()
	defer a.restartMu.Unlock()
	a.mu.Lock()
	active := a.appliedEntry
	inbounds := a.servedInboundsLocked()
	clients := sortedClients(a.users)
	dns, bin, run := a.dns, a.cfg.BinaryPath, a.cfg.RunCmd
	var webhook string
	if a.torrentRecorder != nil && a.torrentProcess == a.proc {
		webhook = a.torrentRecorder.url
	}
	ready := a.proc != nil && a.proc.Running() && bin != ""
	a.mu.Unlock()
	if !ready || len(inbounds) == 0 || !sameEntryFragments(f, active, true) {
		return errors.New("entry geometry unavailable")
	}
	blob, err := renderMultiConfigInto(inbounds, clients, f, inbounds[0].withDefaults().ApiPort, p, dns, webhook, nil)
	if err != nil {
		return errors.New("entry render refused")
	}
	if err = validateConfig(ctx, run, bin, blob); err != nil {
		return errors.New("entry validation refused")
	}
	if err = stage(); err != nil {
		return err
	}
	a.mu.Lock()
	a.cascade, a.policy = f, p
	a.mu.Unlock()
	return a.regenerateLocked(ctx)
}
