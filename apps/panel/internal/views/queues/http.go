package queues

import (
	"context"
	"fmt"
	"net/http"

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
	type path struct {
		Name string `path:"name"`
	}
	type query struct {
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
	huma.Register(api, huma.Operation{OperationID: "listQueueJobs", Method: http.MethodGet, Path: "/api/queues/{name}/jobs", Tags: []string{"queues"}}, func(ctx context.Context, in *struct {
		path
		query
	}) (*jobsOut, error) {
		if in.State == "" {
			in.State = "failed"
		}
		rows, summary, err := store.Jobs(ctx, in.Name, in.State, in.Offset)
		if err != nil {
			return nil, httpjson.Refused(http.StatusNotFound, kernel.Refuse("QUEUE_NOT_FOUND", err.Error()))
		}
		out := &jobsOut{}
		out.Body.Queue, out.Body.Rows, out.Body.PageSize = summary, rows, pageSize
		return out, nil
	})
	type actionInput struct {
		Name   string   `path:"name"`
		Action string   `path:"action"`
		Refs   []string `json:"refs"`
		Offset int      `json:"offset"`
	}
	huma.Register(api, huma.Operation{OperationID: "changeQueue", Method: http.MethodPost, Path: "/api/queues/{name}/{action}", Tags: []string{"queues"}}, func(ctx context.Context, in *actionInput) (*struct {
		Body struct {
			Affected  int `json:"affected"`
			Requested int `json:"requested"`
		}
	}, error) {
		if in.Action == "pause" || in.Action == "resume" {
			if err := store.Pause(ctx, in.Name, in.Action == "pause"); err != nil {
				return nil, httpjson.Refused(http.StatusNotFound, kernel.Refuse("QUEUE_NOT_FOUND", err.Error()))
			}
			return nil, nil
		}
		affected, requested, err := store.Change(ctx, in.Name, in.Action, in.Refs, in.Offset)
		if err != nil {
			return nil, httpjson.Refused(http.StatusConflict, kernel.Refuse("QUEUE_CHANGED", err.Error()))
		}
		out := &struct {
			Body struct {
				Affected  int `json:"affected"`
				Requested int `json:"requested"`
			}
		}{}
		out.Body.Affected, out.Body.Requested = affected, requested
		return out, nil
	})
}
