package snapshot_test

import (
	"bytes"
	"encoding/json"
	"maps"
	"strings"
	"testing"
	"time"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/snapshot"
)

func TestAdditionalFramesKeepHistoricalNameRecordsAndTrackDeletion(t *testing.T) {
	ctx, tx, exec := projectionTables(t)
	fullConfigTables(exec)
	read := func() (*snapshot.RequestPolicy, []byte) {
		t.Helper()
		settings, err := snapshot.ReadDirectSettings(ctx, tx)
		if err != nil {
			t.Fatal(err)
		}
		s := snapshot.Snapshot{Format: snapshot.FormatVersion, BuiltAt: time.Unix(0, 0), DirectHosts: []snapshot.DirectHost{}, DirectSettings: settings}
		wire, err := snapshot.Lines(s)
		if err != nil {
			t.Fatal(err)
		}
		cp, err := snapshot.DecodeLines(bytes.NewReader(wire))
		if err != nil {
			t.Fatal(err)
		}
		return cp.DirectSettings.Full.RequestPolicy, wire
	}
	empty, emptyWire := read()
	if empty.TemplateNames == nil || len(empty.TemplateNames) != 0 || !bytes.Contains(emptyWire, []byte(`"templateNames":0`)) {
		t.Fatal("empty complete catalog lost its marker")
	}
	want := map[snapshot.TemplateKey]struct{}{
		{Type: "stash", Name: " Same "}: {}, {Type: "clash", Name: "Same"}: {},
		{Type: "xray-json", Name: "same"}: {}, {Type: "xray-json-array", Name: "line\nbreak"}: {},
	}
	for key := range want {
		exec(`INSERT INTO subscription_templates(id,type,name,body) VALUES(gen_random_uuid(),$1,$2,'fixture-body')`, key.Type, key.Name)
	}
	// A previous reader expects all rendered template parts before skipping the new kind.
	exec(`INSERT INTO subscription_templates(id,type,name,body) VALUES(gen_random_uuid(),'singbox','normal','{}')`)
	p, wire := read()
	if !maps.Equal(p.TemplateNames, want) {
		t.Fatal("template names changed in the projection or stream")
	}
	seenNames := false
	for _, line := range bytes.Split(bytes.TrimSpace(wire), []byte("\n")) {
		var record map[string]json.RawMessage
		if err := json.Unmarshal(line, &record); err != nil {
			t.Fatal(err)
		}
		switch string(record["kind"]) {
		case `"requestTemplateName"`:
			if len(record) != 3 || record["name"] == nil || record["type"] == nil {
				t.Fatal("a name record contains extra data")
			}
			seenNames = true
		case `"requestTemplate"`:
			if seenNames {
				t.Fatal("name extension interrupted the old reader's frames")
			}
		}
	}
	if !seenNames {
		t.Fatal("missing name records")
	}
	cloned := p.Clone()
	key := snapshot.TemplateKey{Type: "stash", Name: " Same "}
	delete(cloned.TemplateNames, key)
	if _, ok := p.TemplateNames[key]; !ok {
		t.Fatal("catalog clone shared mutable entries")
	}
	exec(`UPDATE subscription_templates SET body='changed-private-document' WHERE type='stash'`)
	_, afterBody := read()
	if bytes.Equal(afterBody, wire) || !p.ExtendedFrames || p.Templates["stash"][" Same "].Body != "fixture-body" {
		t.Fatal("the active additional frame did not participate in the snapshot")
	}
	exec(`DELETE FROM subscription_templates WHERE type='stash'`)
	delete(want, key)
	remaining, afterDelete := read()
	if !maps.Equal(remaining.TemplateNames, want) || bytes.Equal(wire, afterDelete) {
		t.Fatal("deleted template retained")
	}
}

func TestTemplateNamesWireRejectsIncompleteOrRepeatedNames(t *testing.T) {
	p := &snapshot.RequestPolicy{DefaultFormat: "plain", TemplateNames: map[snapshot.TemplateKey]struct{}{
		{Type: "stash", Name: "one"}: {}, {Type: "stash", Name: "two"}: {},
	}}
	s := snapshot.Snapshot{Format: snapshot.FormatVersion, BuiltAt: time.Unix(0, 0), DirectHosts: []snapshot.DirectHost{}, DirectSettings: &snapshot.DirectSettings{Full: &snapshot.FullSettings{RequestPolicy: p}}}
	lines, err := snapshot.Lines(s)
	if err != nil {
		t.Fatal(err)
	}
	for _, change := range [][2]string{
		{`"templateNames":2`, `"templateNames":3`},
		{`"name":"two"`, `"name":"one"`},
		{`"templateNames":2`, `"templateNames":-1`},
		{`"type":"stash"`, `"type":"mihomo"`},
	} {
		changed := strings.Replace(string(lines), change[0], change[1], 1)
		if changed == string(lines) {
			t.Fatal("test did not mutate a record")
		}
		// These must be refused on the record itself, before the end checksum.
		if _, err := snapshot.DecodeLines(strings.NewReader(changed)); err == nil || !strings.Contains(err.Error(), "request policy") {
			t.Fatalf("unexpected rejection for %s: %v", change[0], err)
		}
	}
	p.TemplateNames = nil
	old, err := snapshot.Lines(s)
	if err != nil {
		t.Fatal(err)
	}
	cp, err := snapshot.DecodeLines(bytes.NewReader(old))
	if err != nil || bytes.Contains(old, []byte(`"templateNames"`)) || cp.DirectSettings.Full.RequestPolicy.TemplateNames != nil {
		t.Fatal("historical stream inferred a complete catalog", err)
	}
}
