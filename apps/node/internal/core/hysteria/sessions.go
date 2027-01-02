package hysteria

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"time"

	"github.com/icecompany-tech/iceslab/apps/node/internal/dto"
)

type nativeStream struct {
	Auth    string    `json:"auth"`
	State   string    `json:"state"`
	Started time.Time `json:"initial_at"`
	Active  time.Time `json:"last_active_at"`
	Tx      uint64    `json:"tx"`
	Rx      uint64    `json:"rx"`
}

// Read only the per-stream fields shown to an operator. The core's target
// addresses and the auth callback secret never enter the response or logs.
func (a *Adapter) observedStreams(ctx context.Context) ([]nativeStream, bool, error) {
	a.mu.RLock()
	listen, secret, client, configured := a.cfg.TrafficStatsListen, a.cfg.TrafficStatsSecret, a.cfg.HTTPClient, a.inbound.Port != 0
	a.mu.RUnlock()
	if !configured {
		return nil, false, nil
	}
	if listen == "" || secret == "" || !a.serving() {
		return nil, true, errors.New("Hysteria stats unavailable")
	}
	if client == nil {
		client = &http.Client{Timeout: 4 * time.Second}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+listen+"/dump/streams", nil)
	if err != nil {
		return nil, true, err
	}
	req.Header.Set("Authorization", secret)
	resp, err := client.Do(req)
	if err != nil {
		return nil, true, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, true, errors.New("Hysteria stream dump unavailable")
	}
	var body struct {
		Streams *[]nativeStream `json:"streams"`
	}
	if err = json.NewDecoder(io.LimitReader(resp.Body, 16<<20)).Decode(&body); err != nil || body.Streams == nil {
		return nil, true, errors.New("invalid Hysteria stream dump")
	}
	return *body.Streams, true, nil
}

func (a *Adapter) LiveStreams(ctx context.Context) ([]dto.LiveStream, bool, error) {
	streams, configured, err := a.observedStreams(ctx)
	if err != nil || !configured {
		return nil, configured, err
	}
	a.mu.RLock()
	held := map[string]bool{}
	for _, u := range a.users {
		held[u.UserID] = true
	}
	a.mu.RUnlock()
	out := make([]dto.LiveStream, 0, len(streams))
	for _, s := range streams {
		if s.Auth == "" || s.Started.IsZero() || s.State == "closed" {
			continue
		}
		active := s.Active
		if active.IsZero() {
			active = s.Started
		}
		out = append(out, dto.LiveStream{UserID: s.Auth, StartedAt: s.Started.UTC().Format(time.RFC3339Nano), LastActiveAt: active.UTC().Format(time.RFC3339Nano), Bytes: s.Tx + s.Rx, Removed: !held[s.Auth]})
	}
	return out, true, nil
}
