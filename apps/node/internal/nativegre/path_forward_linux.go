//go:build linux

package nativegre

import (
	"context"
	"fmt"
	"os"
	"strings"
	"syscall"
)

const (
	greIPv4ForwardPath = "/proc/sys/net/ipv4/ip_forward"
	greIPv4ConfRoot    = "/proc/sys/net/ipv4/conf"
)

// checkGREForwarding proves only the local forwarding sysctls and interface
// identity. It does not prove reverse-path reachability or mutate any setting.
func checkGREForwarding(ctx context.Context, namespace uint64, interfaces []int, creating bool) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	unlock, err := lockLinuxNetworkNamespace(namespace)
	if err != nil {
		return err
	}
	defer unlock()

	links, err := openGRENetlink(ctx, namespace)
	if err != nil {
		return err
	}
	defer links.close()
	kernel := rpdbKernel{links}
	dump := func(ctx context.Context, request, reply uint16, body []byte) ([][]byte, error) {
		if _, err := kernel.sendRPDB(ctx, request, syscall.NLM_F_DUMP, body); err != nil {
			return nil, greReadError(err)
		}
		return links.receive(ctx, reply, true)
	}
	inventory, err := dumpInventoryLinks(ctx, dump)
	if err != nil {
		return err
	}
	names := make(map[int]string, len(interfaces))
	for _, index := range interfaces {
		link := inventory[index]
		if link == nil || !validGREForwardInterfaceName(link.name) {
			return greConflict("requested forwarding interface is absent or unsafe")
		}
		if _, exists := names[index]; exists {
			return greConflict("duplicate forwarding interface")
		}
		names[index] = link.name
	}
	return checkGREForwardingSysctls(ctx, interfaces, names, creating, os.ReadFile)
}

func validGREForwardInterfaceName(name string) bool {
	if name == "" || name == "." || name == ".." || name == "all" || name == "default" ||
		len(name) >= syscall.IFNAMSIZ || strings.ContainsAny(name, "/\\") {
		return false
	}
	for _, b := range []byte(name) {
		if b == 0 || b < 0x20 || b == 0x7f {
			return false
		}
	}
	return true
}

type greForwardingReadFile func(string) ([]byte, error)

func checkGREForwardingSysctls(ctx context.Context, interfaces []int, names map[int]string, creating bool, readFile greForwardingReadFile) error {
	if len(interfaces) == 0 || readFile == nil {
		return greConflict("no forwarding interfaces")
	}
	seen := make(map[int]struct{}, len(interfaces))
	seenNames := make(map[string]struct{}, len(interfaces))
	for _, index := range interfaces {
		if index <= 0 || names[index] == "" || !validGREForwardInterfaceName(names[index]) {
			return greConflict("invalid forwarding interface identity")
		}
		if _, exists := seen[index]; exists {
			return greConflict("duplicate forwarding interface")
		}
		if _, exists := seenNames[names[index]]; exists {
			return greConflict("duplicate forwarding interface name")
		}
		seen[index] = struct{}{}
		seenNames[names[index]] = struct{}{}
	}
	forward, err := readGREForwardSysctl(ctx, readFile, greIPv4ForwardPath)
	if err != nil {
		return err
	}
	if forward != 1 {
		return fmt.Errorf("%w: IPv4 forwarding is not enabled", ErrNativeGREUnready)
	}
	all, err := readGREForwardSysctl(ctx, readFile, greIPv4ConfRoot+"/all/rp_filter")
	if err != nil {
		return err
	}
	if !validGREForwardFilterValue(all) {
		return greConflict("unknown all rp_filter mode")
	}
	if creating {
		defaultValue, err := readGREForwardSysctl(ctx, readFile, greIPv4ConfRoot+"/default/rp_filter")
		if err != nil {
			return err
		}
		if !validGREForwardFilterValue(defaultValue) {
			return greConflict("unknown default rp_filter mode")
		}
		if max(all, defaultValue) == 1 {
			return fmt.Errorf("%w: future interface has strict rp_filter", ErrNativeGREUnready)
		}
		if err := requireGREForwardingSysctl(ctx, readFile, greIPv4ConfRoot+"/default/forwarding"); err != nil {
			return err
		}
	}
	for _, index := range interfaces {
		value, err := readGREForwardSysctl(ctx, readFile, greIPv4ConfRoot+"/"+names[index]+"/rp_filter")
		if err != nil {
			return err
		}
		if !validGREForwardFilterValue(value) {
			return greConflict("unknown interface rp_filter mode")
		}
		if max(all, value) == 1 {
			return fmt.Errorf("%w: interface has strict rp_filter", ErrNativeGREUnready)
		}
		if err := requireGREForwardingSysctl(ctx, readFile, greIPv4ConfRoot+"/"+names[index]+"/forwarding"); err != nil {
			return err
		}
	}
	return nil
}

func requireGREForwardingSysctl(ctx context.Context, readFile greForwardingReadFile, path string) error {
	value, err := readGREForwardSysctl(ctx, readFile, path)
	if err != nil {
		return err
	}
	if value != 1 {
		return fmt.Errorf("%w: forwarding is disabled", ErrNativeGREUnready)
	}
	return nil
}

func readGREForwardSysctl(ctx context.Context, readFile greForwardingReadFile, path string) (int, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	raw, err := readFile(path)
	if err != nil {
		return 0, greConflict("required forwarding sysctl is unreadable")
	}
	value := strings.TrimSpace(string(raw))
	switch value {
	case "0":
		return 0, nil
	case "1":
		return 1, nil
	case "2":
		return 2, nil
	default:
		return 0, greConflict("required forwarding sysctl has an unknown value")
	}
}

func validGREForwardFilterValue(value int) bool {
	return value == 0 || value == 1 || value == 2
}
