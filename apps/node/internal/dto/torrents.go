package dto

type TorrentSample struct {
	ID     string `json:"id"`
	UserID string `json:"userId"`
	At     int64  `json:"at"`
	Count  int    `json:"count"`
}
type TorrentObservation struct {
	Complete  bool            `json:"complete"`
	Reporting bool            `json:"reporting"`
	Samples   []TorrentSample `json:"samples"`
}
