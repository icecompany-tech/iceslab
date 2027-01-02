package system

import (
	"context"
	"errors"
	"fmt"
	"math"
	"os"
	"runtime"
	"runtime/metrics"
	"time"

	"github.com/shirou/gopsutil/v4/cpu"
	"github.com/shirou/gopsutil/v4/disk"
	"github.com/shirou/gopsutil/v4/load"
	"github.com/shirou/gopsutil/v4/mem"
	"github.com/shirou/gopsutil/v4/process"
)

type CPU struct {
	LoadPercent   *float64   `json:"loadPercent"`
	SamplePercent float64    `json:"samplePercent"`
	Cores         int        `json:"cores"`
	LoadAvg       [3]float64 `json:"loadavg"`
}

type Capacity struct {
	Total   uint64  `json:"totalBytes"`
	Used    uint64  `json:"usedBytes"`
	Percent float64 `json:"usedPercent"`
}
type Disk struct {
	Capacity
	Path string `json:"path"`
}
type Process struct {
	RSS       uint64  `json:"rssBytes"`
	HeapUsed  uint64  `json:"heapUsedBytes"`
	HeapLimit *uint64 `json:"heapLimitBytes"`
	Uptime    int64   `json:"uptimeSeconds"`
}
type HostMetrics struct {
	CPU     CPU      `json:"cpu"`
	Memory  Capacity `json:"memory"`
	Disk    *Disk    `json:"disk"`
	Process Process  `json:"process"`
}

func capacity(total, available uint64) Capacity {
	used := total - min(total, available)
	var percent float64
	if total > 0 {
		percent = 100 * float64(used) / float64(total)
	}
	return Capacity{Total: total, Used: used, Percent: percent}
}

// CollectHost samples actual host and process resources in the panel process.
// The overview caches one 500 ms sample. An unlimited Go heap has no percentage denominator.
func CollectHost(ctx context.Context) (HostMetrics, error) {
	out := HostMetrics{}
	cores, err := cpu.CountsWithContext(ctx, true)
	if err != nil || cores < 1 {
		return HostMetrics{}, errors.New("read host CPU count")
	}
	out.CPU.Cores = cores
	if runtime.GOOS != "windows" {
		avg, err := load.AvgWithContext(ctx)
		if err != nil {
			return HostMetrics{}, fmt.Errorf("read host load average: %w", err)
		}
		out.CPU.LoadAvg = [3]float64{avg.Load1, avg.Load5, avg.Load15}
		if out.CPU.LoadAvg != [3]float64{} {
			out.CPU.LoadPercent = new(min(100, avg.Load1*100/float64(cores)))
		}
	}
	samples, err := cpu.PercentWithContext(ctx, 500*time.Millisecond, false)
	if err != nil {
		return HostMetrics{}, fmt.Errorf("sample host CPU: %w", err)
	}
	if len(samples) != 1 {
		return HostMetrics{}, errors.New("missing host CPU sample")
	}
	out.CPU.SamplePercent = samples[0]
	ram, err := mem.VirtualMemoryWithContext(ctx)
	if err != nil {
		return HostMetrics{}, fmt.Errorf("read host memory: %w", err)
	}
	out.Memory = capacity(ram.Total, ram.Available)
	if cwd, err := os.Getwd(); err == nil {
		if stat, err := disk.UsageWithContext(ctx, cwd); err == nil {
			out.Disk = &Disk{Capacity: capacity(stat.Total, stat.Free), Path: cwd}
		}
	}
	proc, err := process.NewProcessWithContext(ctx, int32(os.Getpid()))
	if err != nil {
		return HostMetrics{}, fmt.Errorf("open current process: %w", err)
	}
	memory, err := proc.MemoryInfoWithContext(ctx)
	if err != nil {
		return HostMetrics{}, fmt.Errorf("read process memory: %w", err)
	}
	created, err := proc.CreateTimeWithContext(ctx)
	if err != nil {
		return HostMetrics{}, fmt.Errorf("read process startup time: %w", err)
	}
	goMemory := []metrics.Sample{{Name: "/memory/classes/heap/objects:bytes"}, {Name: "/gc/gomemlimit:bytes"}}
	metrics.Read(goMemory)
	out.Process = Process{RSS: memory.RSS, HeapUsed: goMemory[0].Value.Uint64(), Uptime: int64(math.Round(max(0, time.Since(time.UnixMilli(created)).Seconds())))}
	if limit := goMemory[1].Value.Uint64(); limit != math.MaxInt64 {
		out.Process.HeapLimit = &limit
	}
	return out, nil
}
