package main

import (
	"strings"
	"testing"
)

func TestAWGOwnerCommand(t *testing.T) {
	t.Setenv("ICESLAB_STAND_DATABASE_URL", "")
	if err := run([]string{"awg-owner", "unexpected"}); err == nil || err.Error() != "usage: iceslab awg-owner" {
		t.Fatal("owner command accepted arguments")
	}
	if err := run([]string{"awg-owner"}); err == nil || strings.Contains(err.Error(), "usage:") {
		t.Fatal("owner command must require configuration")
	}
}
