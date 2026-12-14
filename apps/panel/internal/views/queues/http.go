package queues

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"strconv"

	"github.com/danielgtaylor/huma/v2"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/httpjson"
)

type storeAPI interface {
	Summary(context.Context) ([]Summary, error)
	Jobs(context.Context, string, string, int) ([]Job, Summary, error)
	Change(context.Context, string, string, []string, int) (int, int, error)
	Pause(context.Context, string, bool) error
}

func Register(api huma.API, store storeAPI) {
	type listOut struct {
		Body struct {
			Queues []Summary `json:"queues"`
		}
	}
	huma.Register(api, huma.Operation{OperationID: "listQueues", Method: http.MethodGet, Path: "/api/queues", Tags: []string{"queues"}}, func(ctx context.Context, _ *struct{}) (*listOut, error) {
		rows, err := store.Summary(ctx)
		if err != nil {
			return nil, fmt.Errorf("list queues: %w", err)
		}
		out := &listOut{}
		out.Body.Queues = rows
		return out, nil
	})
	type jobsInput struct {
		Name   string `path:"name"`
		State  string `query:"state"`
		Offset int    `query:"offset"`
	}
	type jobsOut struct {
		Body struct {
			Queue    Summary `json:"queue"`
			Rows     []Job   `json:"rows"`
			PageSize int     `json:"pageSize"`
		}
	}
	huma.Register(api, huma.Operation{OperationID: "listQueueJobs", Method: http.MethodGet, Path: "/api/queues/{name}/jobs", Tags: []string{"queues"}}, func(ctx context.Context, in *jobsInput) (*jobsOut, error) {
		if in.State == "" {
			in.State = "failed"
		}
		if _, valid := statesFor(in.State); !valid || in.Offset < 0 || in.Offset > maxOffset {
			return nil, httpjson.Refused(400, kernel.Refuse("INVALID", "Invalid queue page"))
		}
		rows, summary, err := store.Jobs(ctx, in.Name, in.State, in.Offset)
		if err != nil {
			return nil, httpjson.Refused(http.StatusNotFound, kernel.Refuse("QUEUE_NOT_FOUND", "Queue unavailable"))
		}
		out := &jobsOut{}
		out.Body.Queue, out.Body.Rows, out.Body.PageSize = summary, rows, pageSize
		return out, nil
	})
	type actionInput struct {
		Name   string `path:"name"`
		Action string `path:"action"`
	}
	type actionOutput struct {
		Body struct {
			Paused    *bool `json:"paused,omitempty"`
			Affected  *int  `json:"affected,omitempty"`
			Requested *int  `json:"requested,omitempty"`
		}
	}
	const path = "/api/queues/{name}/{action}"
	huma.Register(api, huma.Operation{OperationID: "changeQueue", Method: http.MethodPost, Path: path, Tags: []string{"queues"}}, func(ctx context.Context, in *actionInput) (*actionOutput, error) {
		out := &actionOutput{}
		if in.Action == "pause" || in.Action == "resume" {
			if err := store.Pause(ctx, in.Name, in.Action == "pause"); err != nil {
				return nil, httpjson.Refused(http.StatusNotFound, kernel.Refuse("QUEUE_NOT_FOUND", "Queue unavailable"))
			}
			out.Body.Paused = new(in.Action == "pause")
			return out, nil
		}
		if in.Action != "retry" && in.Action != "clear" {
			return nil, httpjson.Refused(404, kernel.Refuse("QUEUE_NOT_FOUND", "Unknown queue action"))
		}
		refs, offset, ok := readSelection(ctx)
		if !ok {
			return nil, httpjson.Refused(400, kernel.Refuse("INVALID", "Invalid queue selection"))
		}
		affected, requested, err := store.Change(ctx, in.Name, in.Action, refs, offset)
		if err != nil {
			return nil, httpjson.Refused(http.StatusConflict, kernel.Refuse("QUEUE_CHANGED", "Could not apply the selection. Refresh the queue and try again."))
		}
		out.Body.Affected, out.Body.Requested = &affected, &requested
		return out, nil
	})
	item := api.OpenAPI().Paths[path]
	op := *item.Post
	schema := &huma.Schema{Type: "object", Required: []string{"refs"}, AdditionalProperties: false, Properties: map[string]*huma.Schema{
		"refs":   {Type: "array", MinItems: new(1), MaxItems: new(pageSize), Items: &huma.Schema{Type: "string", Pattern: refPattern.String()}},
		"offset": {Type: "integer", Minimum: new(0.0), Maximum: new(float64(maxOffset)), Default: 0},
	}}
	op.RequestBody = &huma.RequestBody{Description: "Required for retry and clear. Omit for pause and resume.", Content: map[string]*huma.MediaType{"application/json": {Schema: schema}}}
	item.Post = &op
}

var refPattern = regexp.MustCompile("^[a-f0-9]{64}$")

func readSelection(ctx context.Context) ([]string, int, bool) {
	value, _ := httpjson.ParsedBody(ctx)
	obj, ok := value.(map[string]any)
	if !ok {
		return nil, 0, false
	}
	for key := range obj {
		if key != "refs" && key != "offset" {
			return nil, 0, false
		}
	}
	list, ok := obj["refs"].([]any)
	if !ok || len(list) == 0 || len(list) > pageSize {
		return nil, 0, false
	}
	refs := make([]string, len(list))
	for i, v := range list {
		ref, ok := v.(string)
		if !ok || !refPattern.MatchString(ref) {
			return nil, 0, false
		}
		refs[i] = ref
	}
	offset := 0
	if raw, exists := obj["offset"]; exists {
		n, ok := raw.(json.Number)
		if !ok {
			return nil, 0, false
		}
		parsed, err := strconv.Atoi(n.String())
		if err != nil || parsed < 0 || parsed > maxOffset {
			return nil, 0, false
		}
		offset = parsed
	}
	return refs, offset, true
}
