package queues

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humago"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/httpjson"
)

type recordingQueue struct {
	storeAPI
	called string
}

func (s *recordingQueue) Change(_ context.Context, name, action string, refs []string, offset int) (int, int, error) {
	s.called = fmt.Sprintf("%s/%s/%d/%s", name, action, offset, strings.Join(refs, ","))
	return len(refs), len(refs), nil
}

func (s *recordingQueue) Pause(_ context.Context, name string, paused bool) error {
	s.called = fmt.Sprintf("%s/%t", name, paused)
	return nil
}

func (s *recordingQueue) Jobs(_ context.Context, name, state string, offset int) ([]Job, Summary, error) {
	s.called = fmt.Sprintf("%s/%s/%d", name, state, offset)
	return []Job{}, Summary{}, nil
}

func TestQueueActionHTTP(t *testing.T) {
	mux := http.NewServeMux()
	cfg := huma.DefaultConfig("queues", "test")
	cfg.CreateHooks = nil
	api := humago.New(mux, cfg)
	group := huma.NewGroup(api)
	group.UseMiddleware(httpjson.ParseBody)
	s := &recordingQueue{}
	Register(group, s)
	ref := refFor("node-users", 42)
	body := fmt.Sprintf(`{"refs":["%s"],"offset":50}`, ref)
	for _, tc := range []struct {
		method, path, body, want string
		status                   int
	}{
		{"POST", "retry", body, "node-users/retry/50/" + ref, 200},
		{"POST", "clear", body, "node-users/clear/50/" + ref, 200},
		{"POST", "retry", fmt.Sprintf(`{"refs":["%s"]}`, ref), "node-users/retry/0/" + ref, 200},
		{"POST", "clear", strings.Replace(body, ":50", ":9950", 1), "node-users/clear/9950/" + ref, 200},
		{"GET", "jobs?offset=9950", "", "node-users/failed/9950", 200},
		{"POST", "clear", `{"refs":["` + strings.Repeat(ref+`","`, pageSize) + ref + `"]}`, "", 400},
		{"POST", "pause", "", "node-users/true", 200},
		{"POST", "resume", "", "node-users/false", 200},
		{"GET", "jobs?state=failed&offset=50", "", "node-users/failed/50", 200},
		{"POST", "clear", "", "", 400},
		{"POST", "retry", `{"refs":[]}`, "", 400},
		{"POST", "retry", `{"refs":["bad"]}`, "", 400},
		{"POST", "clear", strings.Replace(body, ":50", ":-1", 1), "", 400},
		{"POST", "retry", strings.Replace(body, ":50", ":9951", 1), "", 400},
		{"POST", "clear", strings.Replace(body, ":50", ":null", 1), "", 400},
		{"POST", "retry", strings.Replace(body, "offset", "unexpected", 1), "", 400},
		{"GET", "jobs?offset=-1", "", "", 400},
		{"GET", "jobs?offset=9951", "", "", 400},
	} {
		s.called = ""
		r := httptest.NewRequest(tc.method, "/api/queues/node-users/"+tc.path, strings.NewReader(tc.body))
		if tc.body != "" {
			r.Header.Set("Content-Type", "application/json")
		}
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		if tc.status == 200 && tc.method == "POST" {
			var response struct {
				Paused    *bool `json:"paused"`
				Requested int   `json:"requested"`
				Affected  int   `json:"affected"`
			}
			if err := json.Unmarshal(w.Body.Bytes(), &response); err != nil {
				t.Fatal(err)
			}
			if tc.path == "pause" || tc.path == "resume" {
				if response.Paused == nil || *response.Paused != (tc.path == "pause") {
					t.Errorf("%s: missing or incorrect paused state", tc.path)
				}
			} else if response.Requested != 1 || response.Affected != 1 {
				t.Errorf("%s: incorrect affected count", tc.path)
			}
		}
		if w.Code != tc.status || s.called != tc.want {
			t.Errorf("%s %s: status %d, got %q want %q", tc.method, tc.path, w.Code, s.called, tc.want)
		}
	}
}
