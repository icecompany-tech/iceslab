package contract

import (
	"errors"
	"strconv"
)

// Require a nonnegative, integral, representable JSON number. Missing and null
// counters must never become zero in a stored cumulative baseline.
type pollCounter struct {
	value   int64
	present bool
}

func (c *pollCounter) UnmarshalJSON(data []byte) error {
	n, e := strconv.ParseInt(string(data), 10, 64)
	if e != nil || n < 0 {
		return errors.New("invalid node counter")
	}
	c.value, c.present = n, true
	return nil
}

type pollStatsWire struct {
	Users []struct {
		UserID     string      `json:"userId"`
		BytesIn    pollCounter `json:"bytesIn"`
		BytesOut   pollCounter `json:"bytesOut"`
		Cumulative *bool       `json:"cumulative,omitempty"`
		Protocol   string      `json:"protocol,omitempty"`
		Engine     string      `json:"engine,omitempty"`
	} `json:"users"`
	Uptime        pollCounter `json:"uptime"`
	TotalBytesIn  pollCounter `json:"totalBytesIn"`
	TotalBytesOut pollCounter `json:"totalBytesOut"`
	Cumulative    bool        `json:"cumulative,omitempty"`
	Cores         []struct {
		Protocol   string      `json:"protocol"`
		Engine     string      `json:"engine"`
		BytesIn    pollCounter `json:"bytesIn"`
		BytesOut   pollCounter `json:"bytesOut"`
		Cumulative bool        `json:"cumulative"`
		NoData     bool        `json:"noData,omitempty"`
	} `json:"cores,omitempty"`
	Lingering *[]PollLingering `json:"lingering,omitempty"`
}

func (w pollStatsWire) stats() (PollStats, error) {
	if w.Users == nil || !w.Uptime.present || !w.TotalBytesIn.present || !w.TotalBytesOut.present {
		return PollStats{}, ErrAgentUnconfirmed
	}
	p := PollStats{Uptime: w.Uptime.value, TotalBytesIn: w.TotalBytesIn.value, TotalBytesOut: w.TotalBytesOut.value, Cumulative: w.Cumulative, Lingering: w.Lingering, Users: make([]PollUserStats, 0, len(w.Users))}
	for _, u := range w.Users {
		if !u.BytesIn.present || !u.BytesOut.present {
			return PollStats{}, ErrAgentUnconfirmed
		}
		p.Users = append(p.Users, PollUserStats{UserID: u.UserID, BytesIn: u.BytesIn.value, BytesOut: u.BytesOut.value, Cumulative: u.Cumulative, Protocol: u.Protocol, Engine: u.Engine})
	}
	if w.Cores != nil {
		p.Cores = make([]PollCoreTotal, 0, len(w.Cores))
	}
	for _, c := range w.Cores {
		if !c.NoData && (!c.BytesIn.present || !c.BytesOut.present) {
			return PollStats{}, ErrAgentUnconfirmed
		}
		p.Cores = append(p.Cores, PollCoreTotal{Protocol: c.Protocol, Engine: c.Engine, BytesIn: c.BytesIn.value, BytesOut: c.BytesOut.value, Cumulative: c.Cumulative, NoData: c.NoData})
	}
	if !p.validate() {
		return PollStats{}, ErrAgentUnconfirmed
	}
	return p, nil
}

// withinPollBudget caps aggregate array slots before encoding/json allocates
// typed slices. A byte limit alone permits millions of tiny null/object rows.
// Full JSON syntax is checked by encoding/json immediately afterwards.
func withinPollBudget(raw []byte, limit int) bool {
	var arrays [128]bool
	depth, slots := 0, 0
	for i := 0; i < len(raw); i++ {
		switch raw[i] {
		case '"':
			for i++; i < len(raw); i++ {
				if raw[i] == '\\' {
					i++
					continue
				}
				if raw[i] == '"' {
					break
				}
			}
		case '[', '{':
			if depth == len(arrays) {
				return false
			}
			arrays[depth] = raw[i] == '['
			if arrays[depth] {
				slots++
			}
			depth++
		case ',', ']', '}':
			if depth == 0 {
				return false
			}
			if raw[i] == ',' {
				if arrays[depth-1] {
					slots++
				}
			} else {
				depth--
			}
		}
		if slots > limit {
			return false
		}
	}
	return depth == 0
}
