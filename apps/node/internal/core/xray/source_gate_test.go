//go:build linux

package xray

import (
	"bytes"
	"encoding/json"
	"net"
	"strings"
	"testing"

	"github.com/google/uuid"
)

func TestSourceGateRenderAndCredentialRemoval(t *testing.T) {
	clients := sourceGateTestClients()
	blob := sourceGateTestConfig(clients)
	inbounds := []InboundConfig{{ID: "binding-a", Tag: "public-a"}}

	drawing, err := renderSourceGates(blob, inbounds, clients)
	if err != nil {
		t.Fatalf("render source gates: %v", err)
	}
	defer drawing.close()
	if len(drawing.gates) != len(clients) {
		t.Fatalf("gate count: got %d, want %d", len(drawing.gates), len(clients))
	}

	var published map[string]json.RawMessage
	if err := json.Unmarshal(drawing.published, &published); err != nil {
		t.Fatalf("published JSON: %v", err)
	}
	var original map[string]json.RawMessage
	if err := json.Unmarshal(blob, &original); err != nil {
		t.Fatalf("original JSON: %v", err)
	}
	if !bytes.Equal(compact(published["dns"]), compact(original["dns"])) {
		t.Fatal("source DNS was changed")
	}
	if !sourceGateHasOutbound(published["outbounds"], "deny", "blackhole") {
		t.Fatal("fallback deny outbound was lost")
	}
	if !sourceGateHasRule(published["routing"], "deny") {
		t.Fatal("fallback deny rule was lost")
	}

	ports := map[int]bool{}
	for _, client := range clients {
		gate := drawing.gates[client.Email]
		if gate == nil || gate.inboundTag != "public-a" || gate.client.ID != client.ID {
			t.Fatal("missing owner gate")
		}
		if gate.profileTCP == nil {
			t.Fatal("owner gate has no relay")
		}
		port := gate.profileTCP.listener.Addr().(*net.TCPAddr).Port
		if ports[port] {
			t.Fatalf("owner relay port reused: %d", port)
		}
		ports[port] = true
	}
	credentials := sourceGatePrivateCredentials(t, published["inbounds"])
	if len(credentials) != len(clients) {
		t.Fatalf("private credential count: got %d, want %d", len(credentials), len(clients))
	}
	seenCredentials := map[string]bool{}
	publicCredentials := map[string]bool{}
	for _, client := range clients {
		publicCredentials[client.ID] = true
	}
	for _, credential := range credentials {
		if seenCredentials[credential] || publicCredentials[credential] {
			t.Fatal("private credential reused")
		}
		seenCredentials[credential] = true
	}
	if _, err := drawing.withPublicRoster(drawing.published, userChange{next: &clients[0]}); err == nil {
		t.Fatal("late revision was allowed to edit a gated owner")
	}

	removed, err := sourceConfigWithoutCredential(blob, "public-a", clients[0])
	if err != nil {
		t.Fatalf("remove owner credential: %v", err)
	}
	if !bytes.Equal(compact(sourceGateTupleRaw(t, blob, "public-a", clients[1])), compact(sourceGateTupleRaw(t, removed, "public-a", clients[1]))) {
		t.Fatal("surviving owner credential was changed")
	}
	if sourceGateTupleCount(t, removed, "public-a", clients[0]) != 0 ||
		sourceGateTupleCount(t, removed, "public-a", clients[1]) != 1 {
		t.Fatal("removal changed the surviving public roster")
	}

	bad := sourceGateTestConfig(clients)
	for _, tc := range []struct {
		name string
		edit func(map[string]any)
	}{
		{name: "duplicate-route", edit: func(doc map[string]any) {
			routing := doc["routing"].(map[string]any)
			rules := routing["rules"].([]any)
			routing["rules"] = append(rules, rules[0])
		}},
		{name: "foreign-owner", edit: func(doc map[string]any) {
			routing := doc["routing"].(map[string]any)
			rules := routing["rules"].([]any)
			rules[0].(map[string]any)["user"] = []string{"owner-foreign"}
		}},
		{name: "duplicate-direct", edit: func(doc map[string]any) {
			outbounds := doc["outbounds"].([]any)
			doc["outbounds"] = append(outbounds, outbounds[0])
		}},
		{name: "one-owner", edit: func(doc map[string]any) {
			in := doc["inbounds"].([]any)[0].(map[string]any)
			in["settings"].(map[string]any)["clients"] = in["settings"].(map[string]any)["clients"].([]any)[:1]
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var doc map[string]any
			if err := json.Unmarshal(bad, &doc); err != nil {
				t.Fatal(err)
			}
			tc.edit(doc)
			mutated, err := json.Marshal(doc)
			if err != nil {
				t.Fatal(err)
			}
			if got, err := renderSourceGates(mutated, inbounds, clients); err == nil || got != nil {
				t.Fatal("malformed or ambiguous source drawing was accepted")
			}
		})
	}

	for _, tc := range []struct {
		name string
		user xrayClient
	}{
		{name: "foreign-id", user: xrayClient{ID: clients[0].ID, Email: "owner-foreign"}},
		{name: "foreign-email", user: xrayClient{ID: uuid.NewString(), Email: clients[0].Email}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := sourceConfigWithoutCredential(blob, "public-a", tc.user); err == nil {
				t.Fatal("foreign credential matched")
			}
		})
	}

	dup := sourceGateTestConfig(clients)
	var duplicate map[string]any
	if err := json.Unmarshal(dup, &duplicate); err != nil {
		t.Fatal(err)
	}
	entry := duplicate["inbounds"].([]any)[0].(map[string]any)
	settings := entry["settings"].(map[string]any)
	settings["clients"] = append(settings["clients"].([]any), map[string]any{"id": clients[0].ID, "email": clients[0].Email})
	dup, err = json.Marshal(duplicate)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := sourceConfigWithoutCredential(dup, "public-a", clients[0]); err == nil {
		t.Fatal("duplicate owner credential was partially removed")
	}
}

func TestSourceRMUConfirmedStrict(t *testing.T) {
	owner := uuid.NewString()
	good := "remove user: " + owner + "\nRemoved 1 user(s) in total.\n"
	cases := []struct {
		name string
		out  string
		user string
		want bool
	}{
		{name: "exact", out: good, user: owner, want: true},
		{name: "rpc-error-zero", out: "rpc error: user not found\nremove user: " + owner + "\nRemoved 0 user(s) in total.\n", user: owner},
		{name: "wrong-owner", out: "remove user: " + uuid.NewString() + "\nRemoved 1 user(s) in total.\n", user: owner},
		{name: "duplicate", out: good + good, user: owner},
		{name: "count-ten", out: "remove user: " + owner + "\nRemoved 10 user(s) in total.\n", user: owner},
		{name: "extra-noise", out: good + "diagnostic\n", user: owner},
		{name: "noncanonical-owner", out: "remove user: " + strings.ToUpper(owner) + "\nRemoved 1 user(s) in total.\n", user: strings.ToUpper(owner)},
		{name: "crlf", out: strings.ReplaceAll(good, "\n", "\r\n"), user: owner},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := sourceRMUConfirmed([]byte(tc.out), tc.user); got != tc.want {
				t.Fatalf("sourceRMUConfirmed(%q) = %t, want %t", tc.name, got, tc.want)
			}
		})
	}
}

func sourceGateTestClients() []xrayClient {
	return []xrayClient{
		{ID: uuid.NewString(), Email: "owner-a", Inbounds: "binding-a", SourceIPv4: "127.0.0.71"},
		{ID: uuid.NewString(), Email: "owner-b", Inbounds: "binding-a", SourceIPv4: "127.0.0.72"},
	}
}

func sourceGateTestConfig(clients []xrayClient) []byte {
	outbounds := []any{
		map[string]any{"tag": "direct-source-owner-a", "protocol": "freedom", "sendThrough": clients[0].SourceIPv4},
		map[string]any{"tag": "direct-source-owner-b", "protocol": "freedom", "sendThrough": clients[1].SourceIPv4},
		map[string]any{"tag": "deny", "protocol": "blackhole"},
	}
	clientsJSON := make([]any, 0, len(clients))
	for _, client := range clients {
		clientsJSON = append(clientsJSON, map[string]any{"id": client.ID, "email": client.Email})
	}
	rules := make([]any, 0, len(clients)+1)
	for _, client := range clients {
		rules = append(rules, map[string]any{
			"type": "field", "user": []string{client.Email}, "inboundTag": []string{"public-a"},
			"ip": []string{"0.0.0.0/0"}, "outboundTag": "direct-source-" + client.Email,
		})
	}
	rules = append(rules, map[string]any{"type": "field", "outboundTag": "deny"})
	doc := map[string]any{
		"dns": map[string]any{"servers": []any{"tcp+local://127.0.0.1:5300"}, "queryStrategy": "UseIPv4"},
		"inbounds": []any{map[string]any{
			"tag": "public-a", "protocol": "vless", "listen": "127.0.0.1", "port": 443,
			"settings": map[string]any{"clients": clientsJSON},
		}},
		"outbounds": outbounds,
		"routing":   map[string]any{"rules": rules},
	}
	blob, _ := json.Marshal(doc)
	return blob
}

func sourceGateHasOutbound(raw json.RawMessage, tag, protocol string) bool {
	var outbounds []map[string]any
	if json.Unmarshal(raw, &outbounds) != nil {
		return false
	}
	for _, outbound := range outbounds {
		if outbound["tag"] == tag && outbound["protocol"] == protocol {
			return true
		}
	}
	return false
}

func sourceGateHasRule(raw json.RawMessage, outbound string) bool {
	var routing struct {
		Rules []struct {
			OutboundTag string `json:"outboundTag"`
		} `json:"rules"`
	}
	if json.Unmarshal(raw, &routing) != nil {
		return false
	}
	for _, rule := range routing.Rules {
		if rule.OutboundTag == outbound {
			return true
		}
	}
	return false
}

func sourceGatePrivateCredentials(t *testing.T, raw json.RawMessage) []string {
	var entries []map[string]json.RawMessage
	if json.Unmarshal(raw, &entries) != nil {
		t.Fatal("invalid published inbounds")
	}
	credentials := []string{}
	for _, entry := range entries {
		var tag string
		_ = json.Unmarshal(entry["tag"], &tag)
		if len(tag) < len(sourceGatePrefix) || tag[:len(sourceGatePrefix)] != sourceGatePrefix {
			continue
		}
		var settings struct {
			Clients []struct{ ID string } `json:"clients"`
		}
		if json.Unmarshal(entry["settings"], &settings) != nil || len(settings.Clients) != 1 || settings.Clients[0].ID == "" {
			t.Fatal("invalid private source gate")
		}
		credentials = append(credentials, settings.Clients[0].ID)
	}
	return credentials
}

func sourceGateTupleCount(t *testing.T, blob []byte, inbound string, want xrayClient) int {
	var doc struct {
		Inbounds []struct {
			Tag      string `json:"tag"`
			Settings struct {
				Clients []struct {
					ID    string `json:"id"`
					Email string `json:"email"`
				} `json:"clients"`
			} `json:"settings"`
		} `json:"inbounds"`
	}
	if err := json.Unmarshal(blob, &doc); err != nil {
		t.Fatal("invalid roster JSON")
	}
	count := 0
	for _, entry := range doc.Inbounds {
		if entry.Tag != inbound {
			continue
		}
		for _, client := range entry.Settings.Clients {
			if client.ID == want.ID && client.Email == want.Email {
				count++
			}
		}
	}
	return count
}

func sourceGateTupleRaw(t *testing.T, blob []byte, inbound string, want xrayClient) json.RawMessage {
	var doc struct {
		Inbounds []struct {
			Tag      string `json:"tag"`
			Settings struct {
				Clients []json.RawMessage `json:"clients"`
			} `json:"settings"`
		} `json:"inbounds"`
	}
	if err := json.Unmarshal(blob, &doc); err != nil {
		t.Fatal("invalid roster JSON")
	}
	for _, entry := range doc.Inbounds {
		if entry.Tag != inbound {
			continue
		}
		for _, raw := range entry.Settings.Clients {
			var client xrayClient
			if json.Unmarshal(raw, &client) == nil && client.ID == want.ID && client.Email == want.Email {
				return raw
			}
		}
	}
	t.Fatal("owner credential not found")
	return nil
}
