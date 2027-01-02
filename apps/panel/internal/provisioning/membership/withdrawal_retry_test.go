package membership

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/riverqueue/river/rivertype"
)

func TestWithdrawalWatchAttempt(t *testing.T) {
	start := time.Unix(1700000000, 543210000)
	next := start.Add(time.Microsecond)
	pair := NodeChange{UserID: uuid.New(), NodeID: uuid.New()}
	args, err := json.Marshal(pair)
	if err != nil {
		t.Fatal(err)
	}
	watch := nodeChangeAfter{NodeChange: pair, BlockedBy: 7, WatchAttempt: start.UnixMicro()}
	row := rivertype.JobRow{
		ID: 7, Queue: queueName, Kind: pair.Kind(), EncodedArgs: args, AttemptedAt: &start,
		State: rivertype.JobStateScheduled, MaxAttempts: 3,
		Metadata: []byte(`{"output":{"state":"agent-unsupported","revision":3}}`),
	}
	if !watch.matches(&row) || !pendingUnsupported(&row) {
		t.Fatal("missing original snoozed attempt")
	}
	for _, mutate := range []func(*rivertype.JobRow){
		func(r *rivertype.JobRow) { r.ID++ },
		func(r *rivertype.JobRow) { r.AttemptedAt = &next },
		func(r *rivertype.JobRow) { r.AttemptedAt = nil },
		func(r *rivertype.JobRow) { r.Queue = entryRosterQueue },
		func(r *rivertype.JobRow) { r.Kind = watch.Kind() },
		func(r *rivertype.JobRow) { r.EncodedArgs = []byte("{") },
		func(r *rivertype.JobRow) {
			r.EncodedArgs, _ = json.Marshal(NodeChange{UserID: uuid.New(), NodeID: pair.NodeID})
		},
		func(r *rivertype.JobRow) {
			r.EncodedArgs, _ = json.Marshal(NodeChange{UserID: pair.UserID, NodeID: uuid.New()})
		},
	} {
		other := row
		mutate(&other)
		if watch.matches(&other) {
			t.Fatal("different child or delivery attempt matched")
		}
	}
	watch.WatchAttempt = 0
	if watch.matches(&row) {
		t.Fatal("legacy deferred job treated as an observed attempt")
	}
}

func TestUnsupportedWithdrawalRetry(t *testing.T) {
	const pending = `{"output":{"state":"agent-unsupported","revision":2},"snoozes":1}`
	target := rivertype.JobRow{State: rivertype.JobStateScheduled, MaxAttempts: 3, Metadata: []byte(pending)}
	candidate := func(row rivertype.JobRow, duplicate bool) bool {
		return unsupportedRetry(&rivertype.JobInsertResult{Job: &row, UniqueSkippedAsDuplicate: duplicate})
	}
	if !candidate(target, true) || candidate(target, false) {
		t.Fatal("must advance only an existing pending job")
	}
	for _, state := range []rivertype.JobState{rivertype.JobStateRunning, rivertype.JobStateRetryable, rivertype.JobStateCompleted, rivertype.JobStateAvailable} {
		other := target
		other.State = state
		if candidate(other, true) {
			t.Fatalf("unexpected retry in %s", state)
		}
	}
	for _, meta := range []string{
		`{`, `{}`, `{"output":{"state":"agent-unsupported"}}`,
		`{"output":{"state":"agent-unconfirmed","revision":2}}`,
		`{"output":{"state":"agent-unsupported","revision":2,"action":"add"}}`,
		`{"output":{"state":"acknowledged","revision":2}}`,
		`{"output":{"state":"personal-withdrawing","revision":2}}`,
	} {
		other := target
		other.Metadata = []byte(meta)
		if candidate(other, true) {
			t.Fatal("invalid or unrelated receipt scheduled a retry")
		}
	}
	target.Attempt = target.MaxAttempts
	if candidate(target, true) {
		t.Fatal("exhausted delivery must use deferred job handling")
	}
}
