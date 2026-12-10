package routepolicies

import (
	"testing"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/routing/edits"
)

func TestParseEditRejectsEmptyPolicy(t *testing.T) {
	c := &edits.Input{Object: map[string]any{
		"name": "empty",
	}}
	_, answer := parseEdit(c, true)
	if answer == nil || answer.Status != 400 {
		t.Fatalf("expected a 400 refusal, got %#v", answer)
	}
}

func TestParseEditRejectsUnknownEntry(t *testing.T) {
	c := &edits.Input{Object: map[string]any{
		"name":         "blocked",
		"blockDomains": []any{"geosite:"},
	}}
	_, answer := parseEdit(c, true)
	if answer == nil || answer.Status != 400 {
		t.Fatalf("expected a 400 refusal, got %#v", answer)
	}
}

func TestParseEditAcceptsKnownEntries(t *testing.T) {
	c := &edits.Input{Object: map[string]any{
		"name":         "known",
		"directDomains": []any{"geosite:cn", "domain:example.com"},
		"blockDomains":  []any{"geoip:private"},
	}}
	in, answer := parseEdit(c, true)
	if answer != nil {
		t.Fatalf("known entries rejected: %#v", answer)
	}
	if in.name == nil || *in.name != "known" || len(in.directDomains) != 2 || len(in.blockDomains) != 1 {
		t.Fatalf("unexpected parsed policy: %#v", in)
	}
}
