package nativegre

import (
	"syscall"
	"testing"
)

func TestKernelUnderlayRequiresSimpleIPv4FIB(t *testing.T) {
	header := make([]byte, rpdbHeaderLen)
	header[0] = syscall.AF_INET
	header[7] = rpdbToTable
	rule := rpdbU32(header, rpdbFRATable, 254)
	rule = putGREAttr(rule, rpdbFRAProtocol, []byte{rpdbProtocol})
	route := rpdbU32(header, syscall.RTA_OIF, 2)
	if checkSimpleIPv4FIB([][]byte{rule}, true) != nil || checkSimpleIPv4FIB([][]byte{route}, false) != nil {
		t.Fatal("plain routes rejected")
	}
	for _, tc := range []struct {
		rule bool
		id   uint16
	}{
		{true, 22}, // FRA_IP_PROTO
		{true, 23}, // FRA_SPORT_RANGE
		{true, 24}, // FRA_DPORT_RANGE
		{true, 10}, // FRA_FWMARK
		{true, 20}, // FRA_UID_RANGE
		{true, 0x777},
		{false, syscall.RTA_MULTIPATH},
		{false, 30}, // RTA_NH_ID
		{false, 22}, // RTA_ENCAP
		{false, 0x777},
	} {
		base := route
		if tc.rule {
			base = rule
		}
		if checkSimpleIPv4FIB([][]byte{base, putGREAttr(base, tc.id, []byte{47})}, tc.rule) == nil {
			t.Fatalf("sensitive FIB attribute accepted: rule=%v kind=%d", tc.rule, tc.id)
		}
	}
	for _, row := range [][]byte{nil, header[:4], append(header, 1), rpdbU32(route, syscall.RTA_OIF, 3)} {
		if checkSimpleIPv4FIB([][]byte{row}, false) == nil {
			t.Fatal("invalid route dump accepted")
		}
	}
}
