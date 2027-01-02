package main

import (
	"strings"
	"testing"
)

func TestAWGOwnerCommand(t *testing.T) {
	t.Setenv("ICESLAB_STAND_DATABASE_URL", "")
	for _, args := range [][]string{{}, {"check"}, {"enable"}, {"verify", "a", "b"}, {"enable", "a", "b", "c", "d"}, {"disable", "a", "b", "c"}} {
		if err := run(append([]string{"awg-device-leases"}, args...)); err == nil || !strings.HasPrefix(err.Error(), "usage: iceslab awg-device-leases ") {
			t.Fatal("missing validation of explicit lease command")
		}
	}
	if err := run([]string{"awg-device-leases", "enable", "a", "b", "c"}); err == nil || strings.Contains(err.Error(), "usage:") {
		t.Fatal("owner settings required for lease command")
	}
	if err := run([]string{"awg-owner", "unexpected"}); err == nil || err.Error() != "usage: iceslab awg-owner" {
		t.Fatal("owner command accepted arguments")
	}
	if err := run([]string{"awg-owner"}); err == nil || strings.Contains(err.Error(), "usage:") {
		t.Fatal("owner command must require configuration")
	}
}
