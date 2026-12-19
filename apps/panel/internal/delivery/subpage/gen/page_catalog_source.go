package gen

import (
	"encoding/json"
	"fmt"
	"os"
)

// PageCatalogSource is the neutral build-time catalog shared by the TS page
// adapter and the future Go registry generator. Icon geometry stays in the
// existing artwork source; this file carries only stable icon references.
type PageCatalogSource struct {
	Clients       map[string]CatalogClient `json:"clients"`
	Apps          []CatalogApp             `json:"apps"`
	PlatformGlyph map[string]string        `json:"platformGlyph"`
	PlatformOrder []string                 `json:"platformOrder"`
	PlatformLabel map[string]string        `json:"platformLabel"`
	AppMark       map[string]string        `json:"appMark"`
}

type CatalogClient struct {
	Name         string            `json:"name"`
	Platforms    []string          `json:"platforms"`
	Site         string            `json:"site,omitempty"`
	Format       string            `json:"format,omitempty"`
	UASamples    []CatalogUASample `json:"uaSamples"`
	UAUnknown    string            `json:"uaUnknown,omitempty"`
	SendsHeaders []string          `json:"sendsHeaders,omitempty"`
	Limits       []string          `json:"limits,omitempty"`
}

type CatalogUASample struct {
	UA     string `json:"ua"`
	Source string `json:"source"`
}

type CatalogApp struct {
	ID          string        `json:"id"`
	Protocols   []string      `json:"protocols"`
	Action      CatalogAction `json:"action"`
	Recommended bool          `json:"recommended,omitempty"`
	Advanced    bool          `json:"advanced,omitempty"`
}

type CatalogAction struct {
	Kind   string `json:"kind"`
	Scheme string `json:"scheme,omitempty"`
}

// PageAppProjection is the registry-facing shape after resolving an app's
// name/platform/site from the shared CLIENTS catalog.
type PageAppProjection struct {
	ID          string        `json:"id"`
	Name        string        `json:"name"`
	Platforms   []string      `json:"platforms"`
	Site        string        `json:"site,omitempty"`
	Protocols   []string      `json:"protocols"`
	Action      CatalogAction `json:"action"`
	Recommended bool          `json:"recommended,omitempty"`
	Advanced    bool          `json:"advanced,omitempty"`
}

func ReadPageCatalog(path string) (PageCatalogSource, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return PageCatalogSource{}, fmt.Errorf("read page catalog: %w", err)
	}
	var source PageCatalogSource
	if err := json.Unmarshal(data, &source); err != nil {
		return PageCatalogSource{}, fmt.Errorf("decode page catalog: %w", err)
	}
	if len(source.Clients) == 0 || len(source.Apps) == 0 || len(source.PlatformOrder) == 0 {
		return PageCatalogSource{}, fmt.Errorf("page catalog is incomplete")
	}
	return source, nil
}

func ProjectPageApps(source PageCatalogSource) ([]PageAppProjection, error) {
	projected := make([]PageAppProjection, 0, len(source.Apps))
	seen := make(map[string]struct{}, len(source.Apps))
	for _, app := range source.Apps {
		if _, ok := seen[app.ID]; ok {
			return nil, fmt.Errorf("page catalog repeats app %q", app.ID)
		}
		seen[app.ID] = struct{}{}
		client, ok := source.Clients[app.ID]
		if !ok {
			return nil, fmt.Errorf("page app %q has no client", app.ID)
		}
		if client.Name == "" || len(client.Platforms) == 0 || len(app.Protocols) == 0 || app.Action.Kind == "" {
			return nil, fmt.Errorf("page app %q is incomplete", app.ID)
		}
		projected = append(projected, PageAppProjection{
			ID: app.ID, Name: client.Name, Platforms: append([]string(nil), client.Platforms...), Site: client.Site,
			Protocols: append([]string(nil), app.Protocols...), Action: app.Action,
			Recommended: app.Recommended, Advanced: app.Advanced,
		})
	}
	return projected, nil
}
