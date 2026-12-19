package system

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/httpjson"
)

type Info struct {
	Current         string  `json:"current"`
	Latest          *string `json:"latest"`
	UpdateAvailable bool    `json:"updateAvailable"`
	ReleaseURL      *string `json:"releaseUrl"`
	Stars           *int64  `json:"stars"`
	CheckedAt       string  `json:"checkedAt"`
}

type Releases struct {
	current, repo, token string
	client               *http.Client
	clock                kernel.Clock
	mu                   sync.Mutex
	checked              time.Time
	cached               Info
}

func NewReleases(current, repo, token string) *Releases {
	if current == "" {
		current = "unknown"
	}
	if repo == "" {
		repo = "icecompany-tech/iceslab"
	}
	return &Releases{current: current, repo: repo, token: token, clock: kernel.SystemClock{}, client: &http.Client{Timeout: 4 * time.Second}}
}

func (s *Releases) get(path string, into any) {
	request, err := http.NewRequestWithContext(context.Background(), http.MethodGet, "https://api.github.com/repos/"+s.repo+path, nil)
	if err != nil {
		return
	}
	request.Header.Set("Accept", "application/vnd.github+json")
	request.Header.Set("User-Agent", "iceslab-panel")
	request.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	if s.token != "" {
		request.Header.Set("Authorization", "Bearer "+s.token)
	}
	response, err := s.client.Do(request)
	if err != nil {
		return
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return
	}
	body, err := io.ReadAll(io.LimitReader(response.Body, (1<<20)+1))
	if err != nil || len(body) > 1<<20 || !json.Valid(body) {
		return
	}
	_ = json.Unmarshal(body, into)
}

// One refresh serves concurrent callers. Both GitHub requests have their own timeout,
// and a failed request leaves the result from its sibling available for six hours.
func (s *Releases) info() Info {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.clock.Now()
	if !s.checked.IsZero() && now.Sub(s.checked) < 6*time.Hour {
		return s.cached
	}
	var release struct {
		Tag string  `json:"tag_name"`
		URL *string `json:"html_url"`
	}
	var repo struct {
		Stars *int64 `json:"stargazers_count"`
	}
	var tasks sync.WaitGroup
	tasks.Go(func() { s.get("/releases/latest", &release) })
	tasks.Go(func() { s.get("", &repo) })
	tasks.Wait()
	out := Info{Current: s.current, ReleaseURL: release.URL, Stars: repo.Stars, CheckedAt: httpjson.ISO(now)}
	if tag := strings.TrimSpace(release.Tag); tag != "" {
		out.Latest = &tag
		out.UpdateAvailable = s.current != "unknown" && newer(tag, s.current)
	}
	s.cached, s.checked = out, now
	return out
}

type output struct{ Body Info }

func Register(api huma.API, releases *Releases) {
	huma.Register(api, huma.Operation{OperationID: "getSystemVersion", Method: http.MethodGet, Path: "/api/system/version", Tags: []string{"system"}, Summary: "Read panel and release versions"}, func(context.Context, *struct{}) (*output, error) { return &output{Body: releases.info()}, nil })
}
