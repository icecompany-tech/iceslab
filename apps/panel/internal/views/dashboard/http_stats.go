// Package dashboard serves operator dashboard read models.
package dashboard

import (
	"math"
	"slices"
	"sort"
	"sync"
	"time"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/httpjson"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/names"
)

type Counts struct {
	Total        uint64 `json:"total"`
	OK           uint64 `json:"ok"`
	ClientErrors uint64 `json:"clientErrors"`
	ServerErrors uint64 `json:"serverErrors"`
}
type Description struct {
	Counts
	P50Ms *int64 `json:"p50Ms"`
	P95Ms *int64 `json:"p95Ms"`
}
type Route struct {
	Route string `json:"route"`
	Description
}
type Sample struct {
	At           string `json:"at"`
	Observed     bool   `json:"observed"`
	Total        uint64 `json:"total"`
	ServerErrors uint64 `json:"serverErrors"`
}
type Report struct {
	StartedAt string   `json:"startedAt"`
	Series    []Sample `json:"series"`
	Rows      []Route  `json:"rows"`
	Description
	PerSecond float64 `json:"perSecond"`
}

func limits() [14]int64 {
	return [...]int64{1, 2, 5, 10, 25, 50, 100, 250, 500, 1000, 2500, 5000, 10000, 30000}
}

type counter struct {
	Counts
	bins  [15]uint64
	maxMs int64
}

func (c *counter) add(other *counter) {
	c.Total += other.Total
	c.OK += other.OK
	c.ClientErrors += other.ClientErrors
	c.ServerErrors += other.ServerErrors
	for i, n := range other.bins {
		c.bins[i] += n
	}
	c.maxMs = max(c.maxMs, other.maxMs)
}
func (c *counter) percentile(fraction float64) *int64 {
	if c.Total == 0 {
		return nil
	}
	threshold := uint64(math.Ceil(float64(c.Total) * fraction))
	var sum uint64
	bounds := limits()
	for i, n := range c.bins {
		sum += n
		if sum >= threshold && i < len(bounds) {
			return new(min(bounds[i], c.maxMs))
		}
	}
	return new(c.maxMs)
}
func (c *counter) describe() Description {
	return Description{Counts: c.Counts, P50Ms: c.percentile(.5), P95Ms: c.percentile(.95)}
}

type bucket struct {
	tick   int64
	routes map[string]*counter
}
type Windows struct {
	started time.Time
	mu      sync.RWMutex
	minutes [60]bucket
	hours   [168]bucket
}

func NewWindows(start time.Time) *Windows {
	return &Windows{started: start.UTC().Truncate(time.Millisecond)}
}
func record(ring []bucket, tick int64, key string, status, bin int, ms int64) {
	slot := &ring[tick%int64(len(ring))]
	if slot.routes == nil || slot.tick != tick {
		*slot = bucket{tick: tick, routes: make(map[string]*counter)}
	}
	c := slot.routes[key]
	if c == nil {
		c = &counter{}
		slot.routes[key] = c
	}
	c.Total++
	switch {
	case status >= 500:
		c.ServerErrors++
	case status >= 400:
		c.ClientErrors++
	case status >= 200 && status < 300:
		c.OK++
	}
	c.bins[bin]++
	c.maxMs = max(c.maxMs, ms)
}
func (w *Windows) Observe(key string, status int, elapsed time.Duration, now time.Time) {
	ms := int64(math.Ceil(float64(max(elapsed, 0)) / float64(time.Millisecond)))
	bounds := limits()
	bin, _ := slices.BinarySearch(bounds[:], ms)
	w.mu.Lock()
	defer w.mu.Unlock()
	record(w.minutes[:], now.UnixMilli()/60000, key, status, bin, ms)
	record(w.hours[:], now.UnixMilli()/3600000, key, status, bin, ms)
}
func (w *Windows) Read(period string, now time.Time) Report {
	ring, width, length := w.hours[:], time.Hour, 24
	switch period {
	case "1h":
		ring, width, length = w.minutes[:], time.Minute, 60
	case "7d":
		length = 168
	}
	first := now.UnixMilli()/width.Milliseconds() - int64(length) + 1
	startMS := w.started.UnixMilli()
	out := Report{StartedAt: httpjson.ISO(w.started), Series: make([]Sample, length), Rows: []Route{}}
	routes := make(map[string]*counter)
	w.mu.RLock()
	for i := range out.Series {
		tick := first + int64(i)
		at := tick * width.Milliseconds()
		sample := Sample{At: httpjson.ISO(time.UnixMilli(at)), Observed: at+width.Milliseconds() > startMS}
		slot := &ring[(tick%int64(len(ring))+int64(len(ring)))%int64(len(ring))]
		if slot.tick == tick {
			for key, c := range slot.routes {
				sum := routes[key]
				if sum == nil {
					sum = &counter{}
					routes[key] = sum
				}
				sum.add(c)
				sample.Total += c.Total
				sample.ServerErrors += c.ServerErrors
			}
		}
		out.Series[i] = sample
	}
	w.mu.RUnlock()
	var all counter
	for key, c := range routes {
		all.add(c)
		out.Rows = append(out.Rows, Route{Route: key, Description: c.describe()})
	}
	sort.Slice(out.Rows, func(i, j int) bool {
		a, b := out.Rows[i], out.Rows[j]
		if a.Total != b.Total {
			return a.Total > b.Total
		}
		return names.Compare(a.Route, b.Route) < 0
	})
	out.Description = all.describe()
	seconds := max(1, float64(now.UnixMilli()-max(startMS, first*width.Milliseconds()))/1000)
	out.PerSecond = float64(all.Total) / seconds
	return out
}
