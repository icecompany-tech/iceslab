package recipes

import (
	"context"
	"fmt"
	"net/http"
	"strings"

	"github.com/danielgtaylor/huma/v2"
)

type deleteInput struct { ID string `path:"id"` }
type hiddenInput struct { Body struct{ IDs []string `json:"ids"` } }
type hiddenOutput struct { Body struct{ Hidden []string `json:"hidden"` } }

// RegisterWrites adds the two persistence mutations. Authentication and the
// recipes scope are supplied by the enclosing API middleware.
func RegisterWrites(api huma.API, s *Store) {
	 huma.Register(api, huma.Operation{OperationID:"deleteMineRecipe", Method:http.MethodDelete, Path:"/api/recipes/mine/{id}", DefaultStatus:http.StatusNoContent}, func(ctx context.Context, in *deleteInput) (*struct{}, error) {
		id := strings.TrimSpace(in.ID); if id == "" || len(id) > 64 { return nil, huma.Error400BadRequest("invalid recipe id") }
		ok, err := s.DeleteMine(ctx,id); if err != nil { return nil, huma.Error500InternalServerError("Internal server error") }; if !ok { return nil, huma.Error404NotFound("RECIPE_NOT_FOUND") }; return &struct{}{}, nil
	})
	huma.Register(api, huma.Operation{OperationID:"replaceHiddenRecipes", Method:"PUT", Path:"/api/recipes/hidden"}, func(ctx context.Context, in *hiddenInput) (*hiddenOutput, error) {
		if len(in.Body.IDs)>1000 { return nil, huma.Error400BadRequest("invalid hidden recipe ids") }
		seen:=map[string]bool{}; ids:=make([]string,0,len(in.Body.IDs)); for _, raw:=range in.Body.IDs { id:=strings.TrimSpace(raw); if id==""||len(id)>64||seen[id] { return nil, huma.Error400BadRequest("invalid hidden recipe ids") }; seen[id]=true; ids=append(ids,id) }
		if err:=s.SetHidden(ctx,ids); err!=nil { return nil, huma.Error500InternalServerError(fmt.Sprintf("hidden recipes: %v",err)) }
		return &hiddenOutput{Body:struct{Hidden []string `json:"hidden"`}{Hidden:ids}},nil
	})
}
