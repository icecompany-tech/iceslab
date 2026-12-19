package app

import (
	"fmt"
	"io"
	"log/slog"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/clientip"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/settings"
)

// OperatorOpenAPI builds the operator stand document from the same Huma route
// registrations as api-stand. It deliberately uses nil stores and never serves
// a request, so exporting the document does not open a database or network
// connection.
func OperatorOpenAPI(version string) ([]byte, error) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	writers, err := newUserManagementWriter(nil, settings.Notifications{}, logger)
	if err != nil {
		return nil, fmt.Errorf("initialize operator OpenAPI writers: %w", err)
	}
	p := Parts{
		Version: version,
		Logger:  logger,
		Client:  clientip.New(0),
	}
	cfg := settings.APIStand{PublicOrigin: "https://127.0.0.1", PanelOrigin: "https://127.0.0.1", PathPrefix: "/sub"}
	routes, err := newStandRoutes(p, nil, nil, writers, cfg)
	if err != nil {
		return nil, fmt.Errorf("register operator OpenAPI routes: %w", err)
	}
	return routes.api.OpenAPIJSON()
}
