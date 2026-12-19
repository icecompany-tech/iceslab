package flags_test

import (
	"testing"
	"time"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/flags"
)

func TestNoFlagOutlivesItsDate(t *testing.T) {
	for _, f := range flags.All() {
		if time.Now().After(f.Until) {
			t.Errorf("%s was due out on %s: %s", f.Name, f.Until.Format(time.DateOnly), f.Why)
		}
		if f.Why == "" {
			t.Errorf("%s says nothing about why it exists", f.Name)
		}
	}
}
