//go:build !linux

package main

func openDeviceKeys(string) (deviceKeys, error) { return nil, errAWGStartup }
