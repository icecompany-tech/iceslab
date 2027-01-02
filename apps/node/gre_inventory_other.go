//go:build !linux

package main

import (
	"github.com/icecompany-tech/iceslab/apps/node/internal/nativegre"
	"github.com/icecompany-tech/iceslab/apps/node/internal/server"
)

func diagnosticGREInventory(string) (server.NativeGREInventorySource, error) {
	return nil, nativegre.ErrNativeGREUnready
}
