package coreinstall

import (
	"bytes"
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
	for _, tc := range []struct{ engine, component, arch, file string }{
		{"xray", "xray", "amd64", "Xray-linux-64.zip"},
		{"hysteria", "hysteria", "armv7", "hysteria-linux-arm"},
		{"mieru", "mita", "arm64", "mita_1.2.3_arm64.deb"},
		{"mtproto", "mtg", "amd64", "mtg-1.2.3-linux-amd64.tar.gz"},
	} {
		t.Run(tc.engine, func(t *testing.T) {
			selection := binaryTicketSelection(tc.engine, tc.arch, tc.file)
			ticket, expires, err := buildBinaryTicket(id, node, tc.engine, tc.arch, selection, at)
			if err != nil || !expires.Equal(at.Add(15*time.Minute)) {
				t.Fatalf("wrong ticket expiry or error: %s %v", expires, err)
			}
			raw, err := base64.RawURLEncoding.DecodeString(ticket)
			if err != nil {
				t.Fatal("ticket is not base64url")
			}
			type asset struct {
				File   string `json:"file"`
				URL    string `json:"url"`
				SHA256 string `json:"sha256"`
			}
			type release struct {
				Catalog bool             `json:"catalog"`
				Version string           `json:"version"`
				Tag     string           `json:"tag"`
				Repo    string           `json:"repo"`
				Assets  map[string]asset `json:"assets"`
			}
			var body struct {
				Purpose  string             `json:"purpose"`
				ID       uuid.UUID          `json:"id"`
				NodeID   uuid.UUID          `json:"nodeId"`
				Engine   string             `json:"engine"`
				Arch     string             `json:"arch"`
				IssuedAt time.Time          `json:"issuedAt"`
				Expires  time.Time          `json:"expiresAt"`
				Versions map[string]release `json:"coreVersions"`
			}
			decoder := json.NewDecoder(bytes.NewReader(raw))
			decoder.DisallowUnknownFields()
			if err := decoder.Decode(&body); err != nil {
				t.Fatalf("node ticket schema refused the release: %v", err)
			}
			if body.Purpose != "iceslab.core-install.v1" || body.ID != id || body.NodeID != node ||
				body.Engine != tc.engine || body.Arch != tc.arch || !body.IssuedAt.Equal(at) || !body.Expires.Equal(expires) || len(body.Versions) != 1 {
				t.Fatal("unexpected ticket identity")
			}
			got := body.Versions[tc.component]
			if !got.Catalog || got.Version != selection.Version || got.Tag != selection.Tag || got.Repo != selection.Repository ||
				len(got.Assets) != 1 || got.Assets[tc.arch] != (asset{File: tc.file, URL: selection.URL, SHA256: selection.SHA256}) {
				t.Fatal("ticket does not contain the exact catalog artifact")
			}
		})
	}
}

func TestBuildBinaryTicketRejectsInvalidArtifact(t *testing.T) {
	for _, tc := range []struct {
		name, engine, arch string
		change             func(*corereleases.InstallSelection)
	}{
		{"different-engine", "xray", "amd64", func(s *corereleases.InstallSelection) { s.Engine = "hysteria" }},
		{"different-arch", "xray", "amd64", func(s *corereleases.InstallSelection) { s.Arch = "arm64" }},
		{"unknown-arch", "xray", "riscv64", func(*corereleases.InstallSelection) {}},
		{"recipe-engine", "amneziawg", "amd64", func(*corereleases.InstallSelection) {}},
		{"unsupported-mita-arch", "mieru", "armv7", func(*corereleases.InstallSelection) {}},
		{"wrong-mita-file-type", "mieru", "amd64", func(*corereleases.InstallSelection) {}},
		{"wrong-mtg-file-type", "mtproto", "amd64", func(*corereleases.InstallSelection) {}},
		{"invalid-file", "xray", "amd64", func(s *corereleases.InstallSelection) { s.URL += "%2Fpayload" }},
		{"file-url-mismatch", "xray", "amd64", func(s *corereleases.InstallSelection) { s.File = "other.zip" }},
		{"missing-catalog-file", "xray", "amd64", func(s *corereleases.InstallSelection) { s.File = "" }},
		{"foreign-origin", "xray", "amd64", func(s *corereleases.InstallSelection) {
			s.URL = "https://example.test/releases/download/v1.2.3/artifact.zip"
		}},
		{"url-query", "xray", "amd64", func(s *corereleases.InstallSelection) { s.URL += "?extra=1" }},
		{"invalid-version", "xray", "amd64", func(s *corereleases.InstallSelection) { s.Version = "1.2.3\n" }},
		{"invalid-sha256", "xray", "amd64", func(s *corereleases.InstallSelection) { s.SHA256 = "short" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			selection := binaryTicketSelection(tc.engine, tc.arch, "artifact.zip")
			if tc.name == "unsupported-mita-arch" {
				selection = binaryTicketSelection(tc.engine, tc.arch, "mita_1.2.3_armv7.deb")
			}
			tc.change(&selection)
			ticket, expires, err := buildBinaryTicket(uuid.New(), uuid.New(), tc.engine, tc.arch, selection, time.Now())
			if err == nil || ticket != "" || !expires.IsZero() {
				t.Fatal("invalid selection produced a ticket")
			}
		})
	}
}

func binaryTicketSelection(engine, arch, file string) corereleases.InstallSelection {
	return corereleases.InstallSelection{
		Engine: engine, Version: "1.2.3", Tag: "v1.2.3", Repository: "owner/repo", Arch: arch,
		File:   file,
		URL:    "https://github.com/owner/repo/releases/download/v1.2.3/" + file,
		SHA256: "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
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
