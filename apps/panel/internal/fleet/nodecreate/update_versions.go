package nodecreate

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/nodecreate/sqlcgen"
	"github.com/jackc/pgx/v5"
)

// ResolveCoreVersionPatch resolves an operator update against the same catalog
// used by node creation. The result is the install-material document, never the
// user-facing labels. A nil patch value restores that component's catalog pin.
func ResolveCoreVersionPatch(ctx context.Context, tx pgx.Tx, current json.RawMessage, selected []string, patch map[string]*string, reset bool) (json.RawMessage, error) {
	pins := map[string]string{}
	if !reset && len(current) > 0 && string(current) != "null" {
		var rows map[string]json.RawMessage
		if err := json.Unmarshal(current, &rows); err != nil {
			return nil, errors.New("invalid stored core versions")
		}
		for component, raw := range rows {
			if string(raw) == "null" {
				continue
			}
			var legacy string
			if json.Unmarshal(raw, &legacy) == nil {
				pins[component] = legacy
				continue
			}
			var row struct {
				Version   string `json:"version"`
				CatalogID string `json:"catalog_id"`
			}
			if json.Unmarshal(raw, &row) != nil {
				return nil, errors.New("invalid stored core version")
			}
			if row.Version == "" {
				continue
			}
			if row.CatalogID != "" {
				pins[component] = row.CatalogID + "@" + row.Version
			} else {
				pins[component] = row.Version
			}
		}
	}
	for component, value := range patch {
		if value == nil {
			delete(pins, component)
		} else {
			pins[component] = strings.TrimSpace(*value)
		}
	}
	m, err := readManifest()
	if err != nil {
		return nil, err
	}
	for component := range pins {
		if _, ok := m[component]; !ok {
			return nil, fmt.Errorf("%s: not a core component", component)
		}
	}
	q := sqlcgen.New(tx)
	c, err := loadCatalog(ctx, q, pins, selected)
	if err != nil {
		return nil, err
	}
	versions, _, err := c.resolve(m, pins, func() ([]string, error) { return selected, nil }, true)
	if err != nil {
		return nil, err
	}
	out, err := json.Marshal(versions)
	if err != nil {
		return nil, errors.New("encode resolved core versions")
	}
	return out, nil
}
