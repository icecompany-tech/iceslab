//go:build !linux

package addressinventory

import "github.com/google/uuid"

func newSystemInventory(_ uuid.UUID, _ []reflector) *Inventory { return nil }
