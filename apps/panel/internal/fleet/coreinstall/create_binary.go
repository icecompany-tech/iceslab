package coreinstall

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/corereleases"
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

func buildBinaryTicket(id, nodeID uuid.UUID, engine, arch string, selection corereleases.InstallSelection, issuedAt time.Time) (string, time.Time, error) {
	if id == uuid.Nil || nodeID == uuid.Nil || engine == "" || arch == "" || selection.URL == "" || selection.SHA256 == "" {
		return "", time.Time{}, errors.New("incomplete core installation ticket")
	}
	if issuedAt.IsZero() {
		issuedAt = time.Now().UTC()
	} else {
		issuedAt = issuedAt.UTC()
	}
	expiresAt := issuedAt.Add(15 * time.Minute)
	versions := map[string]any{selection.Engine: map[string]any{
		"version": selection.Version, "tag": selection.Tag, "repository": selection.Repository,
		"arch": selection.Arch, "url": selection.URL, "sha256": selection.SHA256,
	}}
	body := map[string]any{
		"purpose": "iceslab.core-install.v1", "id": id, "nodeId": nodeID, "engine": engine,
		"arch": arch, "issuedAt": issuedAt, "expiresAt": expiresAt, "coreVersions": versions,
	}
	raw, err := json.Marshal(body)
	if err != nil {
		return "", time.Time{}, fmt.Errorf("encode core installation ticket: %w", err)
	}
	return base64.RawURLEncoding.EncodeToString(raw), expiresAt, nil
}
