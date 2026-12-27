package users_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humago"
	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/contract"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/views/users"
)

type incompleteEndpoints struct{ cause error }

func (r incompleteEndpoints) Endpoints(context.Context, uuid.UUID) (contract.EndpointList, error) {
	return contract.EndpointList{}, fmt.Errorf("incomplete catalog: %w", r.cause)
}

func TestManagedEndpointsNeverUseLegacyRenderer(t *testing.T) {
	for _, tc := range []struct {
		name          string
		cause         error
		status, calls int
	}{
		{"managed", contract.ErrManagedOperatorCatalog, http.StatusServiceUnavailable, 0},
		{"unmanaged control", users.ErrEndpointPreparation, http.StatusNoContent, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mux := http.NewServeMux()
			api := humago.New(mux, huma.DefaultConfig("endpoints", "test"))
			calls := 0
			users.RegisterEndpoints(api, incompleteEndpoints{tc.cause}, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				calls++
				w.WriteHeader(http.StatusNoContent)
			}))
			res := httptest.NewRecorder()
			mux.ServeHTTP(res, httptest.NewRequest(http.MethodGet, "/api/users/"+uuid.NewString()+"/endpoints", nil))
			if calls != tc.calls || res.Code != tc.status {
				t.Fatalf("legacy calls %d, HTTP %d", calls, res.Code)
			}
		})
	}
}
