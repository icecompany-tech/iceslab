package observations

import "github.com/google/uuid"

// Action is the policy action after a threshold is reached.
type Action string

const (
	ActionRecord  Action = "record"
	ActionNotify  Action = "notify"
	ActionDisable Action = "disable"
)

// Decision describes a threshold transition without performing side effects.
// Keeping this pure makes retry and transaction tests deterministic.
type Decision struct {
	Action         Action
	ObservedCount  int64
	Threshold      int64
	WindowHours    int32
	ShouldAnnotate bool
	ShouldDisable  bool
}

// FilterReach keeps only active users whose subscription reaches the polled
// node. The map is intentionally supplied by Subscribers, keeping ownership
// of squad/profile reach outside Metering.
func FilterReach(samples []Sample, allowed map[uuid.UUID]bool) []Sample {
	out := make([]Sample, 0, len(samples))
	for _, sample := range samples {
		if allowed[sample.UserID] {
			out = append(out, sample)
		}
	}
	return out
}

func Decide(action Action, observed, threshold int64, windowHours int32, alreadyActed bool) Decision {
	d := Decision{Action: action, ObservedCount: observed, Threshold: threshold, WindowHours: windowHours}
	if action == ActionRecord || alreadyActed || threshold <= 0 || observed < threshold {
		return d
	}
	d.ShouldAnnotate = true
	d.ShouldDisable = action == ActionDisable
	return d
}
