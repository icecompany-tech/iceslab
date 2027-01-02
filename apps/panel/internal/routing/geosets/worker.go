package geosets

import (
	"context"
	"github.com/google/uuid"
	"github.com/riverqueue/river"
	"time"
)

type fetchJob struct {
	SetID uuid.UUID `json:"setId"`
}

func (fetchJob) Kind() string { return "geo_fetch" }

const geoQueue = "geo_sets"

type fetchWorker struct {
	river.WorkerDefaults[fetchJob]
	service *fetchStore
}

func (*fetchWorker) Timeout(*river.Job[fetchJob]) time.Duration { return 12 * time.Minute }
func (w *fetchWorker) Work(ctx context.Context, j *river.Job[fetchJob]) error {
	return w.service.work(ctx, j.Args.SetID, j)
}
func pinned(k string) (tag, address string) {
	if k == "geosite" {
		tag = "20260922112956"
		return tag, "https://github.com/v2fly/domain-list-community/releases/download/" + tag + "/dlc.dat"
	}
	tag = "202609050329"
	return tag, "https://github.com/v2fly/geoip/releases/download/" + tag + "/geoip.dat"
}
