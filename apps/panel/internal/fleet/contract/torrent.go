package contract

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"time"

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

// PollTorrentObservations reads the node's bounded torrent report. Validation
// is deliberately strict because these values become durable metering rows.
func (t *UserTransport) PollTorrentObservations(ctx context.Context, nodeID uuid.UUID, recording bool) (TorrentObservation, time.Time, error) {
	ctx, cancel := context.WithTimeout(ctx, userAgentTimeout)
	defer cancel()
	res, err := t.requestAgent(ctx, nodeID, http.MethodPost, "/torrent-observations", struct {
		Recording bool `json:"recording"`
	}{recording})
	if err != nil {
		return TorrentObservation{}, time.Time{}, err
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode != http.StatusOK || res.ContentLength > 2<<20 || res.TLS == nil || len(res.TLS.PeerCertificates) == 0 {
		return TorrentObservation{}, time.Time{}, ErrAgentUnconfirmed
	}
	var out TorrentObservation
	dec := json.NewDecoder(io.LimitReader(res.Body, 2<<20))
	if err := dec.Decode(&out); err != nil || len(out.Samples) > 8192 {
		return TorrentObservation{}, time.Time{}, ErrAgentUnconfirmed
	}
	now := time.Now().Unix()
	for _, s := range out.Samples {
		if len(s.ID) != 32 || strings.TrimSpace(s.ID) != s.ID {
			return TorrentObservation{}, time.Time{}, ErrAgentUnconfirmed
		}
		if _, err := hex.DecodeString(s.ID); err != nil || s.UserID == uuid.Nil || s.Count < 1 || s.Count > 2147483647 || s.At < now-180 || s.At > now+2 {
			return TorrentObservation{}, time.Time{}, ErrAgentUnconfirmed
		}
	}
	return out, res.TLS.PeerCertificates[0].NotAfter, nil
}
