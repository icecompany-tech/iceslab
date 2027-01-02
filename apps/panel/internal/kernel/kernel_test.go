package kernel_test

import (
	"testing"
	"time"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
)

func TestParseID(t *testing.T) {
	for in, want := range map[string]kernel.ID{
		"11111111-1111-4111-8111-111111111111": "11111111-1111-4111-8111-111111111111",
		"AAAAAAAA-1111-4111-8111-11111111111F": "aaaaaaaa-1111-4111-8111-11111111111f",
	} {
		if got, ok := kernel.ParseID(in); !ok || got != want {
			t.Errorf("%q: %q %v", in, got, ok)
		}
	}
	for _, in := range []string{"", "root", "11111111111141118111111111111111", "11111111-1111-4111-8111-1111111111111"} {
		if _, ok := kernel.ParseID(in); ok {
			t.Errorf("%q passed", in)
		}
	}
}

func TestAnUnknownFactIsNotFalse(t *testing.T) {
	if v, ok := kernel.Unknown[bool]().Get(); ok || v {
		t.Fatal("unknown read as known")
	}
	if v, ok := kernel.Known(false).Get(); !ok || v {
		t.Fatal("a known false lost")
	}
	if !kernel.Known(0).IsKnown() || kernel.Unknown[int]().IsKnown() {
		t.Fatal("IsKnown")
	}
}

func TestAllows(t *testing.T) {
	for name, c := range map[string]struct {
		p    kernel.Principal
		want bool
	}{
		"session":         {kernel.Principal{AdminID: "a"}, true},
		"token, no scope": {kernel.Principal{Token: &kernel.TokenGrant{}}, true},
		"token, star":     {kernel.Principal{Token: &kernel.TokenGrant{Scopes: []string{"*"}}}, true},
		"token, the one":  {kernel.Principal{Token: &kernel.TokenGrant{Scopes: []string{"users:read"}}}, true},
		"token, another":  {kernel.Principal{Token: &kernel.TokenGrant{Scopes: []string{"nodes:read"}}}, false},
	} {
		if got := c.p.Allows("users:read"); got != c.want {
			t.Errorf("%s: %v", name, got)
		}
	}
}

func TestClocks(t *testing.T) {
	at := time.Date(2026, 11, 9, 12, 0, 0, 0, time.UTC)
	if !kernel.FixedClock(at).Now().Equal(at) {
		t.Fatal("fixed clock moved")
	}
	if time.Since(kernel.SystemClock{}.Now()) > time.Minute {
		t.Fatal("system clock is not now")
	}
}

func TestARefusalSaysItsCode(t *testing.T) {
	r := kernel.Refuse("UNAUTHORIZED", "Signed out")
	if r.Error() != "UNAUTHORIZED: Signed out" || r.Fields != nil {
		t.Fatalf("%+v", r)
	}
}
