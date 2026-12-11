package observations

import (
	"testing"
	"time"

	"github.com/google/uuid"
)

func TestFirstChangedByUserKeepsFirstChangedSample(t *testing.T) {
	u := uuid.New()
	other := uuid.New()
	rows := []ChangedSample{
		{UserID: u, SampleID: "first", At: time.Unix(1, 0)},
		{UserID: u, SampleID: "later", At: time.Unix(2, 0)},
		{UserID: other, SampleID: "other", At: time.Unix(3, 0)},
	}
	got := firstChangedByUser(rows)
	if len(got) != 2 || got[u].SampleID != "first" || got[other].SampleID != "other" {
		t.Fatalf("unexpected selected samples: %#v", got)
	}
}
