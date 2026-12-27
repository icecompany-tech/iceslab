// Package awgports checks for conflicting local sockets before allocating
// an IPv4 address and port range to an AWG exit.
package awgports

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"os"
	"runtime"
	"syscall"
	"time"
)

var (
	ErrInvalidPortCheck            = errors.New("invalid local port check")
	ErrPortConflict                = errors.New("local port range is occupied")
	ErrPortCheckUncertain          = errors.New("local port inventory is incomplete")
	errTCPBoundInactiveUnavailable = fmt.Errorf("%w: TCP_BOUND_INACTIVE support unavailable", ErrPortCheckUncertain)
)

type portQuery struct {
	local       netip.Addr
	protocol    byte
	first, last uint16
}

// CheckLocalPorts requires the caller's verified isolated network namespace
// inode and IPv4 exit address. It samples local sockets without binding any
// ports or changing namespaces. Success does not reserve the range.
func CheckLocalPorts(ctx context.Context, namespace uint64, local netip.Addr, transport string, first, last uint16) error {
	query, err := newPortQuery(local, transport, first, last)
	if err != nil || namespace == 0 {
		return ErrInvalidPortCheck
	}
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()

	return inspectLocalPorts(ctx, namespace, currentNetworkNamespace, func(ctx context.Context) (bool, error) {
		return scanLocalPorts(ctx, query, dumpLocalPorts, kernelHasBoundInactiveTCP)
	})
}

func scanLocalPorts(ctx context.Context, query portQuery, dump func(context.Context, portQuery) (bool, error), hasBoundInactive func() bool) (bool, error) {
	conflict, err := dump(ctx, query)
	if err != nil || conflict {
		return conflict, err
	}
	// Older kernels can silently omit TCP sockets after bind and before
	// listen/connect. Only a negative result needs this completeness proof.
	if query.protocol == syscall.IPPROTO_TCP && !hasBoundInactive() {
		return false, errTCPBoundInactiveUnavailable
	}
	return false, nil
}

func newPortQuery(local netip.Addr, transport string, first, last uint16) (portQuery, error) {
	if !local.Is4() || local.IsUnspecified() || local.IsMulticast() || first == 0 || last < first {
		return portQuery{}, ErrInvalidPortCheck
	}
	if a := local.As4()[0]; a == 0 || a >= 240 {
		return portQuery{}, ErrInvalidPortCheck
	}
	var protocol byte
	switch transport {
	case "tcp":
		protocol = syscall.IPPROTO_TCP
	case "udp":
		protocol = syscall.IPPROTO_UDP
	default:
		return portQuery{}, ErrInvalidPortCheck
	}
	return portQuery{local: local, protocol: protocol, first: first, last: last}, nil
}

func currentNetworkNamespace() (uint64, error) {
	info, err := os.Stat("/proc/thread-self/ns/net")
	if err != nil {
		return 0, ErrPortCheckUncertain
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || stat.Ino == 0 {
		return 0, ErrPortCheckUncertain
	}
	return stat.Ino, nil
}

func inspectLocalPorts(ctx context.Context, namespace uint64, current func() (uint64, error), scan func(context.Context) (bool, error)) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	before, err := current()
	if err != nil || namespace == 0 || before != namespace {
		return ErrPortCheckUncertain
	}
	conflict, scanErr := scan(ctx)
	after, err := current()
	if err != nil || after != before {
		return ErrPortCheckUncertain
	}
	if scanErr != nil {
		return scanErr
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if conflict {
		return ErrPortConflict
	}
	return nil
}
