package contract

import (
	"bytes"
	"encoding/json"
	"errors"
	"math"
	"time"
	"unicode"

	"github.com/google/uuid"
)

type MetricsTarget struct {
	ID      uuid.UUID
	Address string
}
type HostCPU struct {
	UsagePercent float64 `json:"usagePercent"`
	LoadAvg1     float64 `json:"loadAvg1"`
	LoadAvg5     float64 `json:"loadAvg5"`
	LoadAvg15    float64 `json:"loadAvg15"`
	Cores        int     `json:"cores"`
}
type HostMemory struct {
	TotalBytes     uint64  `json:"totalBytes"`
	AvailableBytes uint64  `json:"availableBytes"`
	UsedBytes      uint64  `json:"usedBytes"`
	UsedPercent    float64 `json:"usedPercent"`
}
type HostDisk struct {
	Path        string  `json:"path"`
	TotalBytes  uint64  `json:"totalBytes"`
	UsedBytes   uint64  `json:"usedBytes"`
	UsedPercent float64 `json:"usedPercent"`
}

// HostMetrics is the dashboard's cached host sample. Zeroed sections are a valid
// partial observation when the agent cannot read one of its operating-system counters.
type HostMetrics struct {
	CPU           HostCPU    `json:"cpu"`
	Memory        HostMemory `json:"memory"`
	Disk          HostDisk   `json:"disk"`
	UptimeSeconds int64      `json:"uptimeSeconds"`
	CollectedAt   string     `json:"collectedAt"`
}

func (m HostMetrics) valid() bool {
	finite := func(n float64) bool { return !math.IsNaN(n) && !math.IsInf(n, 0) && n >= 0 }
	for _, n := range []float64{m.CPU.UsagePercent, m.Memory.UsedPercent, m.Disk.UsedPercent} {
		if !finite(n) || n > 100 {
			return false
		}
	}
	if !finite(m.CPU.LoadAvg1) || !finite(m.CPU.LoadAvg5) || !finite(m.CPU.LoadAvg15) || m.CPU.Cores < 0 || m.UptimeSeconds < 0 || len(m.Disk.Path) > 4096 {
		return false
	}
	for _, r := range m.Disk.Path {
		if unicode.IsControl(r) {
			return false
		}
	}
	_, e := time.Parse(time.RFC3339Nano, m.CollectedAt)
	return e == nil
}

// Only project the declared fields. Unknown debug data and secrets added by a
// different agent are never copied into Redis or returned by the operator API.
type metricsWire HostMetrics

func (w *metricsWire) UnmarshalJSON(raw []byte) error {
	invalid := errors.New("invalid host metrics")
	fields, ok := agentFields(raw, false, "cpu", "memory", "disk", "uptimeSeconds", "collectedAt")
	if !ok {
		return invalid
	}
	if bytes.Equal(fields["uptimeSeconds"], []byte("null")) {
		return invalid
	}
	for section, keys := range map[string][]string{
		"cpu":    {"usagePercent", "loadAvg1", "loadAvg5", "loadAvg15", "cores"},
		"memory": {"totalBytes", "availableBytes", "usedBytes", "usedPercent"},
		"disk":   {"path", "totalBytes", "usedBytes", "usedPercent"},
	} {
		values, ok := agentFields(fields[section], false, keys...)
		if !ok {
			return invalid
		}
		for _, v := range values {
			if bytes.Equal(v, []byte("null")) {
				return invalid
			}
		}
		b, e := json.Marshal(values)
		if e != nil {
			return invalid
		}
		fields[section] = b
	}
	clean, e := json.Marshal(fields)
	if e != nil {
		return invalid
	}
	var value HostMetrics
	if json.Unmarshal(clean, &value) != nil || !value.valid() {
		return invalid
	}
	*w = metricsWire(value)
	return nil
}
