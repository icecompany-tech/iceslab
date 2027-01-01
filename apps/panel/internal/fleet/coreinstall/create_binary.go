package coreinstall

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/corereleases"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/nodecreate"
)

// BinaryCreateInput is the transaction-bound portion of a binary installation
// request. Readiness (including the agent architecture) is checked before this
// method and is fenced by Address while the node row is locked.
type BinaryCreateInput struct {
	RequestID, NodeID, OperatorID uuid.UUID
	Engine, Release, Arch         string
	Address                       string
	IssuedAt                      time.Time
}

type BinaryCreateResult struct {
	ID, NodeID      uuid.UUID
	Engine, Status  string
	Ticket          string
	ExpiresAt       time.Time
	ExpectedVersion string
	Existing        bool
	CreatedAt       time.Time
	UpdatedAt       time.Time
}

//nolint:gochecknoglobals // Mirrors the node's immutable binary version grammar.
var binaryTicketVersion = regexp.MustCompile(`^[0-9A-Za-z][0-9A-Za-z.+-]{0,63}$`)

func buildBinaryTicket(id, nodeID uuid.UUID, engine, arch string, selection corereleases.InstallSelection, issuedAt time.Time) (string, time.Time, error) {
	if id == uuid.Nil || nodeID == uuid.Nil || engine != selection.Engine || arch != selection.Arch {
		return "", time.Time{}, errors.New("incompatible core installation selection")
	}
	component, ok := binaryTicketComponent(engine, arch, selection.File)
	if !ok || !binaryTicketVersion.MatchString(selection.Version) ||
		len(selection.SHA256) != 64 || strings.Trim(selection.SHA256, "0123456789abcdef") != "" ||
		!binaryTicketArtifact(selection) {
		return "", time.Time{}, errors.New("invalid core installation artifact")
	}
	if issuedAt.IsZero() {
		issuedAt = time.Now().UTC()
	} else {
		issuedAt = issuedAt.UTC()
	}
	expiresAt := issuedAt.Add(15 * time.Minute)
	release := map[string]any{
		"catalog": true,
		"version": selection.Version,
		"tag":     selection.Tag,
		"assets": map[string]any{arch: map[string]string{
			"file": selection.File, "url": selection.URL, "sha256": selection.SHA256,
		}},
	}
	if selection.Repository != "" {
		release["repo"] = selection.Repository
	}
	body := map[string]any{
		"purpose": "iceslab.core-install.v1", "id": id, "nodeId": nodeID, "engine": engine,
		"arch": arch, "issuedAt": issuedAt, "expiresAt": expiresAt, "coreVersions": map[string]any{component: release},
	}
	raw, err := json.Marshal(body)
	if err != nil {
		return "", time.Time{}, fmt.Errorf("encode core installation ticket: %w", err)
	}
	return base64.RawURLEncoding.EncodeToString(raw), expiresAt, nil
}

// Binary component names and archive rules match nodecreate and the node's installer.
func binaryTicketComponent(engine, arch, file string) (string, bool) {
	switch arch {
	case "amd64", "arm64", "armv7":
	default:
		return "", false
	}
	switch engine {
	case "xray", "singbox", "hysteria":
		return engine, true
	case "mieru":
		return "mita", arch != "armv7" && strings.HasSuffix(strings.ToLower(file), ".deb")
	case "mtproto":
		return "mtg", strings.HasSuffix(strings.ToLower(file), ".tar.gz")
	default:
		return "", false
	}
}

func binaryTicketArtifact(selection corereleases.InstallSelection) bool {
	if selection.File == "" || selection.URL == "" {
		return false
	}
	// Catalog URLs are canonical and may point at a different repository or
	// tag for a custom asset. The file must still be the one verified.
	canonical := nodecreate.ArtifactURL("", "", "", selection.URL)
	return canonical == selection.URL && strings.HasSuffix(canonical, "/"+selection.File)
}
