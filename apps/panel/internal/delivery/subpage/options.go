package subpage

import "slices"

// AppOption is the subset of the page's application catalog used in Settings.
type AppOption struct {
	ID        string   `json:"id"`
	Name      string   `json:"name"`
	Platforms []string `json:"platforms"`
}

func AppOptions() []AppOption {
	list := make([]AppOption, 0, len(activeRegistry.Apps))
	for _, app := range activeRegistry.Apps {
		list = append(list, AppOption{app.ID, app.Name, slices.Clone(app.Platforms)})
	}
	return list
}
