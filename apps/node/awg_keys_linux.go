package main

import "github.com/icecompany-tech/iceslab/apps/node/internal/server"

func openDeviceKeys(path string) (deviceKeys, error) {
	return server.OpenAWGDeviceKeyDirectory(path)
}
