package xray

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"strings"
	"time"

	"github.com/google/uuid"
)

const sourceGatePrefix = "ice-source-gate-"

var errSourceGate = errors.New("cannot prove the Xray source gate drawing")

type sourceGate struct {
	*profileTCP
	client     xrayClient
	inboundTag string
	closed     bool
}

type sourceGateDrawing struct {
	gates      map[string]*sourceGate
	published  []byte
	supervisor *sourceSupervisor
	generation sourceGeneration
}

func (d *sourceGateDrawing) close() {
	if d != nil {
		if d.supervisor != nil {
			d.supervisor.cancel()
		}
		for _, gate := range d.gates {
			gate.close()
		}
	}
}

// renderSourceGates wraps only the generated IPv4 owner route. Its DNS and
// identity catch-all denies and the original freedom outbound remain intact.
// A private, authenticated VLESS hop carries TCP and UDP through the relay.
func renderSourceGates(blob []byte, inbounds []InboundConfig, clients []xrayClient) (_ *sourceGateDrawing, err error) {
	var doc, router tcpObject
	var entries, outbounds, rules []json.RawMessage
	if json.Unmarshal(blob, &doc) != nil || json.Unmarshal(doc["inbounds"], &entries) != nil ||
		json.Unmarshal(doc["outbounds"], &outbounds) != nil || json.Unmarshal(doc["routing"], &router) != nil ||
		json.Unmarshal(router["rules"], &rules) != nil {
		return nil, errSourceGate
	}
	inboundTags := make(map[string]string, len(inbounds))
	for _, in := range inbounds {
		inboundTags[in.ID] = in.withDefaults().Tag
	}
	byOwner, keyCounts, err := sourcePublicCredentials(entries)
	if err != nil {
		return nil, err
	}
	d := &sourceGateDrawing{gates: make(map[string]*sourceGate)}
	defer func() {
		if err != nil {
			d.close()
		}
	}()
	var privateRules []json.RawMessage
	for _, client := range clients {
		if client.SourceIPv4 == "" {
			continue
		}
		inbound := inboundTags[client.Inbounds]
		locations := byOwner[client.Email]
		if inbound == "" || !canonicalSourceUUID(client.ID) || d.gates[client.Email] != nil ||
			len(locations) != 1 || locations[0].inbound != inbound || locations[0].id != client.ID ||
			keyCounts[strings.ToLower(client.ID)] != 1 {
			return nil, errSourceGate
		}
		directTag := "direct-source-" + client.Email
		if !hasSourceFreedom(outbounds, directTag, client.SourceIPv4) {
			return nil, errSourceGate
		}
		index, err := sourceGateRule(rules, inbound, client.Email, directTag)
		if err != nil {
			return nil, err
		}
		suffix := uuid.NewString()
		privateTag, outboundTag := sourceGatePrefix+"in-"+suffix, sourceGatePrefix+"out-"+suffix
		hop := profileHop{address: "@ice-entry-" + suffix, credential: uuid.NewString()}
		relay, err := newProfileTCP(hop.address, client.Email)
		if err != nil {
			return nil, err
		}
		d.gates[client.Email] = &sourceGate{profileTCP: relay, client: client, inboundTag: inbound}
		entries = append(entries, tcpJSON(map[string]any{
			"tag": privateTag, "protocol": "vless", "listen": hop.address,
			"settings": map[string]any{"decryption": "none", "clients": []any{map[string]any{"id": hop.credential}}},
		}))
		outbounds = append(outbounds, hop.outbound(outboundTag, relay.listener.Addr().(*net.TCPAddr).Port))
		rules[index] = sourceIPv4OwnerRule(inbound, client.Email, outboundTag)
		privateRules = append(privateRules, tcpJSON(map[string]any{
			"type": "field", "inboundTag": []string{privateTag}, "outboundTag": directTag,
		}))
	}
	if len(d.gates) < 2 {
		return nil, errSourceGate
	}
	doc["inbounds"], doc["outbounds"] = tcpJSON(entries), tcpJSON(outbounds)
	router["rules"] = tcpJSON(append(privateRules, rules...))
	doc["routing"] = tcpJSON(router)
	d.published, err = json.MarshalIndent(doc, "", "  ")
	return d, err
}

type sourceCredentialLocation struct{ inbound, id string }

func sourcePublicCredentials(entries []json.RawMessage) (map[string][]sourceCredentialLocation, map[string]int, error) {
	byOwner := make(map[string][]sourceCredentialLocation)
	keyCounts := make(map[string]int)
	for _, raw := range entries {
		var entry struct {
			Tag      string
			Settings struct{ Clients []struct{ ID, Email string } }
		}
		if json.Unmarshal(raw, &entry) != nil {
			return nil, nil, errSourceGate
		}
		for _, client := range entry.Settings.Clients {
			byOwner[client.Email] = append(byOwner[client.Email], sourceCredentialLocation{entry.Tag, client.ID})
			keyCounts[strings.ToLower(client.ID)]++
		}
	}
	return byOwner, keyCounts, nil
}

func hasSourceFreedom(outbounds []json.RawMessage, tag, ip string) bool {
	expected := tcpJSON(map[string]string{"tag": tag, "protocol": "freedom", "sendThrough": ip})
	matches := 0
	for _, raw := range outbounds {
		var outbound struct{ Tag string }
		if json.Unmarshal(raw, &outbound) != nil {
			return false
		}
		if outbound.Tag == tag {
			if !bytes.Equal(compact(raw), expected) {
				return false
			}
			matches++
		}
	}
	return matches == 1
}

func sourceIPv4OwnerRule(inbound, owner, outbound string) json.RawMessage {
	return tcpJSON(map[string]any{
		"type": "field", "user": []string{owner}, "inboundTag": []string{inbound},
		"ip": []string{"0.0.0.0/0"}, "outboundTag": outbound,
	})
}

func sourceGateRule(rules []json.RawMessage, inbound, owner, outbound string) (int, error) {
	index := -1
	expected := sourceIPv4OwnerRule(inbound, owner, outbound)
	for i, raw := range rules {
		var rule struct{ OutboundTag string }
		if json.Unmarshal(raw, &rule) != nil {
			return -1, errSourceGate
		}
		if rule.OutboundTag != outbound {
			continue
		}
		if index != -1 || !bytes.Equal(compact(raw), expected) {
			return -1, errSourceGate
		}
		index = i
	}
	if index < 0 {
		return -1, errSourceGate
	}
	return index, nil
}

// sourceConfigWithoutCredential removes exactly one public (inbound, owner,
// UUID) tuple. The closed gate's rule, port and private hop are retained in
// this process and its respawn config until a full drawing replaces it.
func sourceConfigWithoutCredential(blob []byte, inboundTag string, user xrayClient) ([]byte, error) {
	var doc tcpObject
	var entries []tcpObject
	if json.Unmarshal(blob, &doc) != nil || json.Unmarshal(doc["inbounds"], &entries) != nil {
		return nil, errSourceGate
	}
	removed := false
	for _, entry := range entries {
		var tag string
		if json.Unmarshal(entry["tag"], &tag) != nil {
			return nil, errSourceGate
		}
		var settings tcpObject
		if json.Unmarshal(entry["settings"], &settings) != nil {
			return nil, errSourceGate
		}
		var clients []json.RawMessage
		if raw := settings["clients"]; len(raw) != 0 && json.Unmarshal(raw, &clients) != nil {
			return nil, errSourceGate
		}
		for i, raw := range clients {
			var identity struct{ ID, Email string }
			if json.Unmarshal(raw, &identity) != nil {
				return nil, errSourceGate
			}
			if identity.Email != user.Email && !strings.EqualFold(identity.ID, user.ID) {
				continue
			}
			if removed || tag != inboundTag || identity.Email != user.Email || identity.ID != user.ID {
				return nil, errSourceGate
			}
			removed = true
			settings["clients"] = tcpJSON(append(clients[:i:i], clients[i+1:]...))
			entry["settings"] = tcpJSON(settings)
		}
	}
	if !removed {
		return nil, errSourceGate
	}
	doc["inbounds"] = tcpJSON(entries)
	return json.MarshalIndent(doc, "", "  ")
}

// An ordinary live change may edit just that owner's public VLESS roster.
// Keep the verified drawing, including private inbounds and closed paths.
func (d *sourceGateDrawing) withPublicRoster(rendered []byte, change userChange) ([]byte, error) {
	var current, next tcpObject
	var inbounds, desired []tcpObject
	if json.Unmarshal(d.published, &current) != nil || json.Unmarshal(rendered, &next) != nil ||
		json.Unmarshal(current["inbounds"], &inbounds) != nil || json.Unmarshal(next["inbounds"], &desired) != nil ||
		len(inbounds) != len(desired)+len(d.gates) {
		return nil, errSourceGate
	}
	owner := change.next
	if owner == nil {
		owner = change.prev
	}
	if owner == nil || d.gates[owner.Email] != nil {
		return nil, errSourceGate
	}
	for i, entry := range desired {
		previous := inbounds[i]
		if bytes.Equal(tcpJSON(previous), tcpJSON(entry)) {
			continue
		}
		if !bytes.Equal(entry["protocol"], tcpJSON("vless")) {
			return nil, errSourceGate
		}
		oldStatic, oldRoster, err := splitSourceRoster(previous, owner.Email)
		if err != nil {
			return nil, err
		}
		newStatic, newRoster, err := splitSourceRoster(entry, owner.Email)
		if err != nil || !bytes.Equal(oldStatic, newStatic) || !bytes.Equal(oldRoster, newRoster) {
			return nil, errSourceGate
		}
		inbounds[i] = entry
	}
	current["inbounds"] = tcpJSON(inbounds)
	return json.MarshalIndent(current, "", "  ")
}

// Compare everything except the one email eligible for the live operation.
func splitSourceRoster(entry tcpObject, owner string) (static, roster []byte, err error) {
	var settings tcpObject
	var clients []json.RawMessage
	if json.Unmarshal(entry["settings"], &settings) != nil || json.Unmarshal(settings["clients"], &clients) != nil {
		return nil, nil, errSourceGate
	}
	others := make([]json.RawMessage, 0, len(clients))
	for _, raw := range clients {
		var client struct{ Email string }
		if json.Unmarshal(raw, &client) != nil || client.Email == "" {
			return nil, nil, errSourceGate
		}
		if client.Email != owner {
			others = append(others, raw)
		}
	}
	delete(settings, "clients")
	candidate := make(tcpObject, len(entry))
	for key, value := range entry {
		candidate[key] = value
	}
	candidate["settings"] = tcpJSON(settings)
	return tcpJSON(candidate), tcpJSON(others), nil
}

// Xray 26.3.27 reports the target and count even when the CLI exits zero on
// a failed removal. Require exactly one successful receipt for this owner.
func sourceRMUConfirmed(out []byte, owner string) bool {
	return canonicalSourceUUID(owner) &&
		bytes.Equal(out, []byte("remove user: "+owner+"\nRemoved 1 user(s) in total.\n"))
}

// Called with restartMu held, after removing the desired grant. A handled
// error leaves the gate closed; the caller must stop the core without ACK.
func (a *Adapter) revokeGatedSourceLocked(ctx context.Context, user xrayClient, before, after time.Time) (handled bool, err error) {
	a.entryLaunchMu.Lock()
	defer a.entryLaunchMu.Unlock()
	d := a.sourceGates
	if d == nil {
		return false, nil
	}
	gate := d.gates[user.Email]
	if gate == nil {
		return false, nil
	}
	if gate.closed {
		return true, errSourceGate
	}
	gate.closed = true
	gate.bind(xrayClient{})
	if after.IsZero() || !time.Now().Before(before) || !time.Now().Before(after) {
		return false, nil // Expiry and the final source use the existing full regeneration.
	}

	a.mu.Lock()
	proc, lifetime, clock := a.proc, a.procLifetime, a.sourceClock
	cfg := a.cfg
	apiPort := cfg.Inbound.withDefaults().ApiPort
	inbound, known := a.inbounds[user.Inbounds]
	currentTag := inbound.withDefaults().Tag
	a.mu.Unlock()
	if gate.client.ID != user.ID || gate.client.Inbounds != user.Inbounds || gate.client.SourceIPv4 != user.SourceIPv4 ||
		!known || currentTag != gate.inboundTag || a.entryHalted || !a.configPublished || proc == nil ||
		!proc.Running() || lifetime == nil || lifetime.Err() != nil || clock == nil || !clock.deadline.Equal(before) ||
		!time.Now().Before(before) || !time.Now().Before(after) || cfg.RunCmd == nil || a.CoreVersion() != "26.3.27" {
		return true, errSourceGate
	}
	proof, err := d.confirmSourceGeneration(ctx, proc, lifetime, before, cfg)
	if err != nil {
		return true, err
	}
	blob, err := sourceConfigWithoutCredential(d.published, gate.inboundTag, user)
	if err != nil {
		return true, err
	}
	call, cancel := context.WithTimeout(ctx, apiCallTimeout)
	defer cancel()
	supervisor := d.supervisor
	previous := supervisor.publication.Swap(nil) // An uncertain write cannot authorize a respawn.
	if !previous.matches(cfg.ConfigPath) || !proof.current(supervisor, lifetime) {
		return true, errSourceGate
	}
	out, err := cfg.RunCmd(call, cfg.BinaryPath, "api", "rmu", fmt.Sprintf("--server=127.0.0.1:%d", apiPort),
		"-tag="+gate.inboundTag, user.Email)
	if err != nil || call.Err() != nil || !sourceRMUConfirmed(out, user.Email) || !proof.current(supervisor, lifetime) {
		return true, errSourceGate
	}
	if err := d.publishSourceRoster(cfg.ConfigPath, blob, lifetime, proof, previous); err != nil {
		return true, err
	}
	a.mu.Lock()
	proved := proof.current(supervisor, lifetime) && clock.renew(before, after)
	a.mu.Unlock()
	if !proved {
		return true, errSourceGate
	}
	return true, nil
}
