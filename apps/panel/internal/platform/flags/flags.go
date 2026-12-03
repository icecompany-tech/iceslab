// Package flags lists what is temporary. Every flag and compatibility branch has a
// date, and past it a test goes red (codex, rule 12): temporary does not become
// permanent by being forgotten.
package flags

import "time"

// Flag is one temporary thing.
type Flag struct {
	Name string
	// Until is the day after which the flag has to be gone from the code.
	Until time.Time
	Why   string
}

// All lists them.
func All() []Flag {
	return []Flag{
		{
			Name:  "ICESLAB_EDGE_PROBE",
			Until: time.Date(2027, time.February, 1, 0, 0, 0, 0, time.UTC),
			Why:   "the service route the C0 gates are checked through, before the first real route of C1",
		},
	}
}
