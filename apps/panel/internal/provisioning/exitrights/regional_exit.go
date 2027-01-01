package exitrights

import "time"

// RegionalExitEvidence is internal to the planning transaction. Neither
// addresses nor inventory bodies are operator request parameters.
type RegionalExitEvidence struct {
	ClaimBeforeRemoval bool
	Stamp, NAT         [32]byte
	Until              time.Time
}
