package main

import (
	"strings"
	"testing"
)

func TestAWGPortLookupCommand(t *testing.T) {
	t.Setenv("ICESLAB_STAND_DATABASE_URL", "")
	if err := run([]string{"awg-port-lookup", "extra"}); err == nil || err.Error() != "usage: iceslab awg-port-lookup" {
		t.Fatal("unexpected arguments must fail before reading settings")
	}
	if err := run([]string{"awg-port-lookup"}); err == nil || !strings.Contains(err.Error(), "ICESLAB_STAND_DATABASE_URL") {
		t.Fatal("lookup requires an explicit stand database")
	}
}
