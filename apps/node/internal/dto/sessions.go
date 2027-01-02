package dto

// Each row describes one address in the core's current online map.
// LastSeen is the last connection arrival for that address, not a session start.
type LiveAddress struct {
	Email    string `json:"email"`
	Address  string `json:"address"`
	LastSeen int64  `json:"lastSeen"`
	Removed  bool   `json:"removed"`
}

// The native HY2 dump contains TCP streams, without the remote client's address.
type LiveStream struct {
	UserID       string `json:"userId"`
	StartedAt    string `json:"startedAt"`
	LastActiveAt string `json:"lastActiveAt"`
	Bytes        uint64 `json:"bytes,string"`
	Removed      bool   `json:"removed"`
}
type LiveSessions struct {
	Streams  []LiveStream  `json:"streams,omitempty"`
	Sources  []string      `json:"sources,omitempty"`
	Rows     []LiveAddress `json:"rows"`
	Complete bool          `json:"complete"`
	Ticket   string        `json:"ticket,omitempty"`
}
type RestartSessions struct {
	Ticket  string `json:"ticket"`
	Engine  string `json:"engine"`
	Scope   string `json:"scope"`
	Email   string `json:"email"`
	Address string `json:"address"`
}
