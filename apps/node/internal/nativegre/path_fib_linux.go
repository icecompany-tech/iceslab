package nativegre

import (
	"context"
	"errors"
	"net/netip"
	"syscall"
)

// Called under the exclusive projection lease. Some kernels reject
// RTA_IP_PROTO=47 with EOPNOTSUPP. A protocol-neutral lookup is meaningful
// only in a simple dedicated IPv4 FIB without transport selectors, ECMP,
// nexthop groups, encapsulation or opaque extensions. This reports local
// routing geometry only. A separate two-ended protocol 47 proof is mandatory.
func readKernelUnderlay(ctx context.Context, ns uint64, src, dst netip.Addr, ifindex int) (Underlay, error) {
	path, err := readGREUnderlay(ctx, ns, src, dst, ifindex)
	if !errors.Is(err, syscall.EOPNOTSUPP) {
		return path, err
	}
	r, err := openGRENetlink(ctx, ns)
	if err != nil {
		return Underlay{}, err
	}
	defer r.close()
	k := rpdbKernel{r}
	for _, q := range []struct {
		request, reply uint16
		rule           bool
	}{
		{syscall.RTM_GETRULE, syscall.RTM_NEWRULE, true},
		{syscall.RTM_GETROUTE, syscall.RTM_NEWROUTE, false},
	} {
		req := make([]byte, rpdbHeaderLen)
		req[0] = syscall.AF_INET
		if _, err := k.sendRPDB(ctx, q.request, syscall.NLM_F_DUMP, req); err != nil {
			return Underlay{}, greReadError(err)
		}
		rows, err := r.receive(ctx, q.reply, true)
		if err != nil {
			return Underlay{}, err
		}
		if err = checkSimpleIPv4FIB(rows, q.rule); err != nil {
			return Underlay{}, err
		}
	}
	return readGREGenericUnderlay(ctx, ns, src, dst, ifindex)
}

func checkSimpleIPv4FIB(rows [][]byte, rule bool) error {
	if len(rows) == 0 {
		return ErrNativeGREUnready
	}
	for _, row := range rows {
		if len(row) < rpdbHeaderLen || row[0] != syscall.AF_INET || row[1] > 32 || row[2] > 32 || row[3] != 0 {
			return greConflict("unsupported FIB header")
		}
		attrs, err := parseGREAttrs(row[rpdbHeaderLen:], false)
		if err != nil {
			return err
		}
		for key := range attrs {
			if rule {
				// FRA_PROTOCOL is the administrative owner. FRA_IP_PROTO,
				// port ranges and selectors such as marks are not allowed.
				switch key {
				case syscall.RTA_DST, syscall.RTA_SRC, rpdbFRAIIF, rpdbFRAPriority, rpdbFRASuppressLen, rpdbFRATable, rpdbFRAProtocol:
				default:
					return greConflict("IPv4 rule prevents protocol-independent lookup")
				}
			} else {
				switch key {
				case syscall.RTA_TABLE, syscall.RTA_DST, syscall.RTA_OIF, syscall.RTA_PRIORITY, syscall.RTA_PREFSRC, syscall.RTA_GATEWAY, syscall.RTA_METRICS:
				default:
					return greConflict("IPv4 route prevents protocol-independent lookup")
				}
			}
		}
	}
	return nil
}
