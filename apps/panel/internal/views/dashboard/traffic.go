package dashboard

import (
	"math"
	"time"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/httpjson"
)

const maxSafeBytes = 1<<53 - 1

type trafficSlot struct {
	at       int64
	bytes    float64
	complete bool
}
type seriesPoint struct {
	At            string   `json:"at"`
	Bytes         *float64 `json:"bytes"`
	PreviousBytes *float64 `json:"previousBytes"`
}
type trafficSeries struct {
	Period           string        `json:"period"`
	Points           []seriesPoint `json:"points"`
	CanCompareTotals bool          `json:"canCompareTotals"`
}

func seriesWindow(period string) (int, time.Duration) {
	switch period {
	case "1h":
		return 60, time.Minute
	case "7d":
		return 7, 24 * time.Hour
	case "30d":
		return 30, 24 * time.Hour
	case "90d":
		return 90, 24 * time.Hour
	default:
		return 0, 0
	}
}

func buildSeries(period string, end time.Time, slots []trafficSlot) trafficSeries {
	n, step := seriesWindow(period)
	currentStart := end.Add(-time.Duration(n) * step)
	previousStart := currentStart.Add(-time.Duration(n) * step)
	recorded := make(map[int64]float64, len(slots))
	complete := period != "1h" && len(slots) == 2*n
	for _, slot := range slots {
		recorded[slot.at] = slot.bytes
		complete = complete && slot.complete
	}
	var sum, priorSum float64
	series := trafficSeries{Period: period, Points: make([]seriesPoint, n)}
	for i := range series.Points {
		at := currentStart.Add(time.Duration(i) * step)
		point := seriesPoint{At: httpjson.ISO(at)}
		if b, ok := recorded[at.Unix()]; ok {
			point.Bytes = &b
			sum += b
		}
		if b, ok := recorded[previousStart.Add(time.Duration(i)*step).Unix()]; ok {
			point.PreviousBytes = &b
			priorSum += b
		}
		series.Points[i] = point
	}
	series.CanCompareTotals = complete && math.Abs(sum) <= maxSafeBytes && math.Abs(priorSum) <= maxSafeBytes
	return series
}

type timeWindow struct {
	name         string
	since, until time.Time
}

func overviewWindows(now time.Time) []timeWindow {
	now = now.UTC()
	today := now.Truncate(24 * time.Hour)
	week := now.AddDate(0, 0, -7)
	month := today.AddDate(0, 0, -30)
	cal := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, time.UTC)
	year := time.Date(now.Year(), time.January, 1, 0, 0, 0, 0, time.UTC)
	return []timeWindow{
		{"todayBytes", today, time.Time{}}, {"yesterdayBytes", today.AddDate(0, 0, -1), today},
		{"last7dBytes", week, time.Time{}}, {"last30dBytes", month, time.Time{}},
		{"calendarMonthBytes", cal, time.Time{}}, {"currentYearBytes", year, time.Time{}},
		{"prev7dBytes", now.AddDate(0, 0, -14), week}, {"prev30dBytes", now.AddDate(0, 0, -60), month},
		{"lastCalendarMonthBytes", cal.AddDate(0, -1, 0), cal}, {"lastYearBytes", year.AddDate(-1, 0, 0), year},
	}
}
