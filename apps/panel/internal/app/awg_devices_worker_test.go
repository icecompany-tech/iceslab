package app

import (
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/riverqueue/river"
	"github.com/riverqueue/river/rivertype"
)

func TestAWGDevicesWorkerRegistration(t *testing.T) {
	workers := river.NewWorkers()
	queues := map[string]river.QueueConfig{scheduleQueue: {MaxWorkers: 1}}
	if registerAWGDevicesWorker(nil, workers, queues) == nil ||
		queues[awgDevicesQueue].MaxWorkers != 1 || queues[scheduleQueue].MaxWorkers != 1 {
		t.Fatal("AWG reconciliation must register a separate single-worker queue")
	}
	if err := river.AddWorkerSafely(workers, &awgDevicesWorker{}); err == nil {
		t.Fatal("AWG worker kind was not registered")
	}
	periodic := awgDevicesPeriodicOptions()
	if !periodic.RunOnStart || periodic.ID != awgDevicesQueue || awgDevicesInterval != 20*time.Second {
		t.Fatal("AWG reconciliation must enqueue on startup and every 20 seconds")
	}
	args, opts := awgDevicesJob()
	unfinished := []rivertype.JobState{
		rivertype.JobStateAvailable, rivertype.JobStatePending, rivertype.JobStateRunning,
		rivertype.JobStateRetryable, rivertype.JobStateScheduled,
	}
	if args.Kind() != awgDevicesQueue || opts.Queue != awgDevicesQueue ||
		opts.MaxAttempts != 1 || !slices.Equal(opts.UniqueOpts.ByState, unfinished) ||
		opts.UniqueOpts.ByPeriod != 0 || opts.UniqueOpts.ByArgs || opts.UniqueOpts.ByQueue || opts.UniqueOpts.ExcludeKind {
		t.Fatal("AWG sweeps must remain unique by kind until the previous job finishes")
	}
	if got := (&awgDevicesWorker{}).Timeout(nil); got <= 0 || got >= awgDevicesInterval {
		t.Fatalf("work timeout must be bounded below the periodic interval: %v", got)
	}
}

func TestReconcileAWGDevicesRejectsMissingDependencies(t *testing.T) {
	if err := ReconcileAWGDevices(t.Context(), nil, nil); !errors.Is(err, errAWGDevicesReconcile) {
		t.Fatalf("unexpected missing dependencies result: %v", err)
	}
}
