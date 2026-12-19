package contract

import (
	"github.com/google/uuid"
)

// TorrentSample is one bounded observation returned by a node.
type TorrentSample struct {
	ID     string    `json:"id"`
	UserID uuid.UUID `json:"userId"`
	At     int64     `json:"at"`
	Count  int       `json:"count"`
}

type TorrentObservation struct {
	Complete  bool            `json:"complete"`
	Reporting bool            `json:"reporting"`
	Samples   []TorrentSample `json:"samples"`
}
