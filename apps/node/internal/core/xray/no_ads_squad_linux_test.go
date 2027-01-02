//go:build linux

package xray

import (
	"encoding/json"
	"os"
	"testing"

	"github.com/google/uuid"
)

type noAdsDrawing struct {
	Mode, BaseDigest string
	RoutingRules     []json.RawMessage
	Policy           json.RawMessage
}
type noAdsSquad struct {
	A, B, KeyA, KeyB                               string
	Issued                                         map[string]string
	Before, After, Handover, Restricted, Withdrawn noAdsDrawing
	Socks                                          []json.RawMessage
}

func TestNoAdsLiveSquad(t *testing.T) {
	s := loadNoAdsSquad(t)
	runNoAdsLive(t, &s)
}

func TestNoAdsLiveHandover(t *testing.T) {
	s := loadNoAdsSquad(t)
	for _, d := range []noAdsDrawing{s.Handover, s.Restricted, s.Withdrawn} {
		if d.Mode != "handover" || d.BaseDigest == "" || d.BaseDigest != s.Handover.BaseDigest || len(d.RoutingRules) == 0 || len(d.Policy) == 0 {
			t.Fatal("invalid handover state")
		}
	}
	s.Before, s.After = s.Handover, s.Withdrawn
	runNoAdsLive(t, &s)
}

func loadNoAdsSquad(t *testing.T) noAdsSquad {
	requireNoAdsIsolation(t)
	path := os.Getenv("ICESLAB_NO_ADS_SQUAD_FILE")
	if path == "" {
		t.Skip("requires the isolated PostgreSQL squad handoff")
	}
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm() != 0600 || info.Size() > 65536 {
		t.Fatal("invalid squad fixture")
	}
	blob, err := os.ReadFile(path)
	var s noAdsSquad
	if err != nil || json.Unmarshal(blob, &s) != nil || s.Before.BaseDigest == "" || s.Before.BaseDigest != s.After.BaseDigest || s.Before.Mode != "legacy" || s.After.Mode != "legacy" || s.A == s.B || s.KeyA == s.A || s.KeyB == s.B || s.KeyA == s.KeyB || len(s.Issued) != 5 {
		t.Fatal("invalid squad drawings")
	}
	for key, id := range map[string]string{"A0001": s.KeyA, "A0002": s.KeyA, "A1701": s.KeyA, "A1702": s.KeyA, "B0001": s.KeyB} {
		parsed, err := uuid.Parse(id)
		if err != nil || parsed == uuid.Nil || parsed.String() != id || s.Issued[key] != id[:14]+key[1:]+id[18:] {
			t.Fatal("wrong public profile identity")
		}
	}
	return s
}
