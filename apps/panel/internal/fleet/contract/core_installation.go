package contract

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"

	"github.com/google/uuid"
)

// CoreInstallation is the bounded status envelope returned by the node
// installer. The panel reconciler validates job identity and engine before
// interpreting status-specific fields.
type CoreInstallation struct {
	ID           string `json:"id"`
	Engine       string `json:"engine"`
	Status       string `json:"status"`
	Version      string `json:"version,omitempty"`
	ToolsVersion string `json:"toolsVersion,omitempty"`
	Code         string `json:"code,omitempty"`
}

type SubmitCoreInstallationInput struct {
	Ticket      string `json:"ticket"`
	Certificate string `json:"certificate"`
	Signature   string `json:"signature"`
}

func (t *UserTransport) CoreInstallation(ctx context.Context, nodeID, jobID uuid.UUID) (CoreInstallation, error) {
	res, err := t.requestAgent(ctx, nodeID, http.MethodGet, "/core-installations/"+jobID.String(), nil)
	if err != nil {
		return CoreInstallation{}, err
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode != http.StatusOK {
		return CoreInstallation{}, fmt.Errorf("core installation status HTTP %d", res.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	if err != nil || len(body) > 1<<20 {
		return CoreInstallation{}, ErrAgentUnconfirmed
	}
	var out CoreInstallation
	if json.Unmarshal(body, &out) != nil || out.ID != jobID.String() || out.Engine == "" || out.Status == "" {
		return CoreInstallation{}, ErrAgentUnconfirmed
	}
	return out, nil
}

func (t *UserTransport) SubmitCoreInstallation(ctx context.Context, nodeID, jobID uuid.UUID, in SubmitCoreInstallationInput) (CoreInstallation, error) {
	res, err := t.requestAgent(ctx, nodeID, http.MethodPut, "/core-installations/"+jobID.String(), in)
	if err != nil {
		return CoreInstallation{}, err
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode != http.StatusOK {
		return CoreInstallation{}, fmt.Errorf("submit core installation HTTP %d", res.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	if err != nil || len(body) > 1<<20 {
		return CoreInstallation{}, ErrAgentUnconfirmed
	}
	var out CoreInstallation
	if json.Unmarshal(body, &out) != nil || out.ID != jobID.String() {
		return CoreInstallation{}, ErrAgentUnconfirmed
	}
	return out, nil
}
