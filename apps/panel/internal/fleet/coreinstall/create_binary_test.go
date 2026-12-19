package coreinstall

import (
	"encoding/base64"
	"encoding/json"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/corereleases"
)

func TestBuildBinaryTicketContract(t *testing.T) {
	id, node := uuid.New(), uuid.New()
	at := time.Date(2026, 12, 11, 1, 2, 3, 0, time.UTC)
	ticket, expires, err := buildBinaryTicket(id, node, "xray", "amd64", corereleases.InstallSelection{
		Engine: "xray", Version: "1.2.3", Tag: "v1.2.3", Repository: "owner/repo", Arch: "amd64",
		URL: "https://github.com/owner/repo/releases/download/v1.2.3/xray", SHA256: "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
	}, at)
	if err != nil || !expires.Equal(at.Add(15*time.Minute)) {
		t.Fatalf("ticket=%q expires=%s err=%v", ticket, expires, err)
	}
	raw, err := base64.RawURLEncoding.DecodeString(ticket)
	if err != nil {
		t.Fatal(err)
	}
	var body struct {
		Purpose string    `json:"purpose"`
		ID      uuid.UUID `json:"id"`
		NodeID  uuid.UUID `json:"nodeId"`
		Arch    string    `json:"arch"`
		Expires time.Time `json:"expiresAt"`
		Versions map[string]map[string]any `json:"coreVersions"`
	}
	if err := json.Unmarshal(raw, &body); err != nil {
		t.Fatal(err)
	}
	if body.Purpose != "iceslab.core-install.v1" || body.ID != id || body.NodeID != node || body.Arch != "amd64" || !body.Expires.Equal(expires) || body.Versions["xray"]["url"] == nil {
		t.Fatalf("unexpected ticket body: %#v", body)
	}
}

func TestRecipeTicketContract(t *testing.T) {
	id, node := uuid.New(), uuid.New()
	at := time.Date(2026, 12, 11, 1, 2, 3, 0, time.UTC)
	recipe := json.RawMessage(`{"engine":"tproxy-server","commit":"0123456789abcdef0123456789abcdef01234567"}`)
	body, err := json.Marshal(map[string]any{"purpose": "iceslab.core-install.v1", "id": id, "nodeId": node, "engine": "tproxy-server", "arch": "amd64", "issuedAt": at, "expiresAt": at.Add(15 * time.Minute), "recipe": recipe})
	if err != nil { t.Fatal(err) }
	decoded := base64.RawURLEncoding.EncodeToString(body)
	raw, err := base64.RawURLEncoding.DecodeString(decoded)
	if err != nil { t.Fatal(err) }
	var got struct { Purpose string `json:"purpose"`; ID, NodeID uuid.UUID; Engine, Arch string; Recipe json.RawMessage `json:"recipe"` }
	if err := json.Unmarshal(raw, &got); err != nil { t.Fatal(err) }
	if got.Purpose != "iceslab.core-install.v1" || got.ID != id || got.NodeID != node || got.Engine != "tproxy-server" || got.Arch != "amd64" || string(got.Recipe) != string(recipe) { t.Fatalf("unexpected recipe ticket: %#v", got) }
}
