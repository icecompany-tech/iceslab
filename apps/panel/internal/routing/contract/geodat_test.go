package contract

import "testing"

func TestAnIPv6RunOfZerosFolds(t *testing.T) {
	ip := []byte{0x20, 0x01, 0x0d, 0xb8, 0, 0, 0, 0, 0, 1, 0, 0, 0, 0, 0, 1}
	if got := formatIP(ip); got != "2001:db8::1:0:0:1" {
		t.Fatalf("got %s", got)
	}
	if got := jsString("a\u2028\"\x01"); got != "\"a\u2028\\\"\\u0001\"" {
		t.Fatalf("got %s", got)
	}
}
