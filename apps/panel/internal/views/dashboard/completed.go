package dashboard

import (
	"math/big"
	"time"

	meter "github.com/icecompany-tech/iceslab/apps/panel/internal/metering/contract/overview/sqlcgen"
)

func completedTraffic(today time.Time, rows []meter.CompletedDaysRow) map[string]any {
	days := make(map[string]meter.CompletedDaysRow, len(rows))
	for _, d := range rows {
		days[d.DateKey] = d
	}
	result := map[string]any{}
	current, previous, toUsers, fromUsers := new(big.Int), new(big.Int), new(big.Int), new(big.Int)
	comparable, directions := true, true
	points := make([]map[string]any, 30)
	for i := range points {
		at := today.AddDate(0, 0, i-30)
		key := at.Format(time.DateOnly)
		cur, ok := days[key]
		prev, pok := days[at.AddDate(0, 0, -30).Format(time.DateOnly)]
		if ok && pok {
			current.Add(current, big.NewInt(cur.TotalBytes))
			previous.Add(previous, big.NewInt(prev.TotalBytes))
			points[i] = map[string]any{"date": key, "bytes": cur.TotalBytes, "previousBytes": prev.TotalBytes}
		} else {
			comparable = false
		}
		if ok && cur.ToUsersBytes != nil && cur.FromUsersBytes != nil {
			toUsers.Add(toUsers, big.NewInt(*cur.ToUsersBytes))
			fromUsers.Add(fromUsers, big.NewInt(*cur.FromUsersBytes))
		} else {
			directions = false
		}
	}
	maxBytes := big.NewInt(maxSafeBytes)
	if comparable && current.Cmp(maxBytes) <= 0 && previous.Cmp(maxBytes) <= 0 {
		result["dailyComparison"] = points
	}
	if directions && new(big.Int).Add(toUsers, fromUsers).Cmp(maxBytes) <= 0 {
		result["monthlyDirections"] = map[string]int64{"toUsers": toUsers.Int64(), "fromUsers": fromUsers.Int64()}
	}
	return result
}
