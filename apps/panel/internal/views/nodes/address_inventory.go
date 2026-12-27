package nodes

import (
	"context"
	"time"

	"github.com/google/uuid"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/contract/addressinventory"
)

type addressInventoryReader interface {
	Read(context.Context, uuid.UUID, time.Time) (addressinventory.Inventory, bool, error)
}

type addressInventoryOutput struct {
	CacheControl       string `header:"Cache-Control"`
	Generation         string `header:"X-Iceslab-Inventory-Generation"`
	Revision           string `header:"X-Iceslab-Inventory-Revision"`
	ExpectationVersion string `header:"X-Iceslab-Expectation-Version"`
	Body               addressinventory.Inventory
}
