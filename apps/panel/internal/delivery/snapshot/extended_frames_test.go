package snapshot_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/snapshot"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/contract"
)

func TestExtendedFramesAndIndependentRevocation(t *testing.T) {
	now := time.Unix(1, 0).UTC()
	full := &snapshot.FullSettings{TLSFragment: true, RequestPolicy: &snapshot.RequestPolicy{
		DefaultFormat: "plain", ExtendedFrames: true, TemplateNames: map[snapshot.TemplateKey]struct{}{},
		Templates: map[string]map[string]snapshot.RequestTemplate{},
	}}
	for _, typ := range []string{"singbox", "mihomo", "stash", "clash", "xray-json", "xray-json-array"} {
		body := strings.Repeat("猫", 100000)
		if typ == "stash" {
			body = strings.Repeat("x", (256<<10)+1)
		}
		full.RequestPolicy.Templates[typ] = map[string]snapshot.RequestTemplate{"Same": {Type: typ, Name: "Same", ID: typ, Body: body}}
		if typ != "singbox" && typ != "mihomo" {
			full.RequestPolicy.TemplateNames[snapshot.TemplateKey{Type: typ, Name: "Same"}] = struct{}{}
		}
	}
	rule := json.RawMessage("{\"fixture\":\"" + strings.Repeat("a", 400000) + "\"}")
	full.CustomRules = []json.RawMessage{rule, json.RawMessage("[1]")}
	s := snapshot.Snapshot{Format: snapshot.FormatVersion, BuiltAt: now, DirectHosts: []snapshot.DirectHost{{
		ID: "host", BindingID: "binding", NodeID: "node", ProfileID: "profile", Kind: "unsupported", Full: &snapshot.FullHostOptions{ExtendedFormats: true, StashDisabled: true, XrayJSONArrayDisabled: true},
	}}, DirectSettings: &snapshot.DirectSettings{Full: full}, Users: []contract.UserRecord{{
		ID: "11111111-1111-4111-8111-111111111111", Username: "fixture", ShortID: "one", Status: "active", TokenSHA256: strings.Repeat("ab", 32), RevokedAt: &now,
	}}}
	wire, err := snapshot.Lines(s)
	if err != nil {
		t.Fatal(err)
	}
	// Replay the previous reader's declared counts and accepted subtype. It
	// still needs all its names and body parts before an unknown record.
	legacyBodies, legacyNames := 0, 0
	extended := false
	for _, line := range bytes.Split(bytes.TrimSpace(wire), []byte("\n")) {
		var row struct {
			Kind, Type                                            string
			Templates, TemplateNames, ExtraTemplates, Part, Parts int
		}
		if err = json.Unmarshal(line, &row); err != nil {
			t.Fatal(err)
		}
		switch row.Kind {
		case "requestPolicy":
			if row.Templates != 2 || row.TemplateNames != 4 || row.ExtraTemplates != 4 {
				t.Fatal("wrong completeness counts")
			}
			legacyBodies, legacyNames = row.Templates, row.TemplateNames
		case "requestTemplate":
			if extended || row.Type != "singbox" && row.Type != "mihomo" || legacyBodies < 1 {
				t.Fatal("unknown frame presented to historical reader")
			}
			if row.Part == row.Parts {
				legacyBodies--
			}
		case "requestTemplateName":
			if extended || legacyBodies != 0 || legacyNames < 1 {
				t.Fatal("historical name order changed")
			}
			legacyNames--
		case "requestTemplateExtra", "requestRoutingPart":
			if legacyNames != 0 || legacyBodies != 0 {
				t.Fatal("extension interrupted prior records")
			}
			extended = true
		}
	}
	got, err := snapshot.DecodeLines(bytes.NewReader(wire))
	if err != nil {
		t.Fatal(err)
	}
	f := got.DirectSettings.Full
	if !extended || !f.RequestPolicy.ExtendedFrames || !f.RequestPolicy.Templates["stash"]["Same"].Unavailable ||
		f.RequestPolicy.Templates["xray-json"]["Same"].Body != full.RequestPolicy.Templates["xray-json"]["Same"].Body ||
		!f.TLSFragment || len(f.CustomRules) != 2 || !bytes.Equal(f.CustomRules[0], rule) || !bytes.Equal(f.CustomRules[1], []byte("[1]")) ||
		len(got.Users) != 1 || got.Users[0].RevokedAt == nil || !got.Users[0].RevokedAt.Equal(now) {
		t.Fatal("independent frame, routing rules or revocation lost")
	}
	for _, pair := range [][2]string{{"\"extendedFormats\":true", "\"extendedFormats\":false"}, {"\"extraTemplates\":4", "\"extraTemplates\":3"}, {"\"routingParts\":2", "\"routingParts\":3"}} {
		changed := bytes.Replace(wire, []byte(pair[0]), []byte(pair[1]), 1)
		_, err = snapshot.DecodeLines(bytes.NewReader(changed))
		if bytes.Equal(changed, wire) || !errors.Is(err, snapshot.ErrBroken) || strings.Contains(err.Error(), "checksum") {
			t.Fatalf("did not catch incomplete data at its record: %v", err)
		}
	}
	s.DirectHosts[0].Full = nil
	if _, err = snapshot.Lines(s); !errors.Is(err, snapshot.ErrBroken) {
		t.Fatal("publisher certified unknown host format gates")
	}
}

func TestStoredXraySettingsAndLegacyScope(t *testing.T) {
	ctx, tx, exec := projectionTables(t)
	fullConfigTables(exec)
	read := func() *snapshot.FullSettings {
		t.Helper()
		s, err := snapshot.ReadDirectSettings(ctx, tx)
		if err != nil {
			t.Fatal(err)
		}
		return s.Full
	}
	exec(`INSERT INTO app_settings(key,value) VALUES ('subscriptionTlsFragment','true'),('subscriptionCustomRoutingRules','[{"tag":"fixture"},[1,2]]')`)
	s := read()
	if !s.TLSFragment || s.XrayRulesUnavailable || len(s.CustomRules) != 2 {
		t.Fatal("xray settings incomplete")
	}
	exec(`UPDATE app_settings SET value='[{"tag":"fixture"},null]' WHERE key='subscriptionCustomRoutingRules'`)
	if s = read(); len(s.CustomRules) != 0 || s.XrayRulesUnavailable {
		t.Fatal("one scalar must discard the legacy list")
	}
	exec(`UPDATE app_settings SET value=jsonb_build_array(jsonb_build_object('oversize',repeat('x',16777217))) WHERE key='subscriptionCustomRoutingRules'`)
	if s = read(); len(s.CustomRules) != 0 || !s.XrayRulesUnavailable || s.MihomoUnavailable || !s.RequestPolicy.ExtendedFrames {
		t.Fatal("one oversized routing list affected independent formats")
	}
}
