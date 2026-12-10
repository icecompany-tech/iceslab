package system

import (
	"context"
	"testing"
)

func TestHostMeasurements(t *testing.T) {
	got, err := CollectHost(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if got.CPU.Cores < 1 || got.CPU.SamplePercent < 0 || got.CPU.SamplePercent > 100 || got.Memory.Total == 0 || got.Memory.Used > got.Memory.Total || got.Disk == nil || got.Disk.Path == "" || got.Disk.Total == 0 || got.Process.RSS == 0 || got.Process.HeapUsed == 0 {
		t.Fatalf("invalid local host measurements: %+v", got)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := CollectHost(ctx); err == nil {
		t.Fatal("CPU sampling ignored cancellation")
	}
}
