package main

import (
	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/node/internal/nativegre"
	"github.com/icecompany-tech/iceslab/apps/node/internal/server"
)

func diagnosticGREInventory(node string) (server.NativeGREInventorySource, error) {
	if !nativegre.TrustedInventoryBinary() {
		return nil, nativegre.ErrNFTFence
	}
	id, err := uuid.Parse(node)
	if err != nil {
		return nil, nativegre.ErrNativeGREInvalid
	}
	inventory, err := nativegre.NewLinuxInventory(id)
	if err != nil {
		return nil, err
	}
	return inventory.Snapshot, nil
}
