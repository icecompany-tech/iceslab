//go:build !linux

package amneziawg

func ManagedInterfacesAbsent(string) bool { return false }
