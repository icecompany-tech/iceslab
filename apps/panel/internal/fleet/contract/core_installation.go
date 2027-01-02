package contract

import "errors"

var ErrCoreInstallationNotFound = errors.New("core installation not found")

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
