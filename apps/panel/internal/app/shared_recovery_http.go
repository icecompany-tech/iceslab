package app

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/httpjson"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/exitrights"
)

const recoveryPath = sharedPoolPath + "/recovery"

type recoveryChange struct {
	revision int64
	failedID string
	digest   string
	batch    int
}

type recoveryMoveView struct {
	UserID string `json:"userId" format:"uuid"`
	From   string `json:"fromAddressId" format:"uuid"`
	To     string `json:"toAddressId" format:"uuid"`
}

type recoveryView struct {
	Revision int64              `json:"revision"`
	Digest   string             `json:"digest"`
	Moves    []recoveryMoveView `json:"moves" nullable:"false"`
}

type recoveryReply struct{ Body recoveryView }

func registerSharedRecovery(api huma.API, p Parts, pool *pgxpool.Pool, origin string) {
	private := huma.NewGroup(api)
	private.UseMiddleware(func(ctx huma.Context, next func(huma.Context)) {
		ctx.SetHeader("Cache-Control", "private, no-store")
		next(ctx)
	})
	admin := authenticatedGroup(private, p.Auth, nil, coreReleaseAdmin)
	admin.UseMiddleware(productAccessGuard(origin))
	huma.Register(admin, huma.Operation{
		OperationID: "recoverSharedPool", Method: http.MethodPost, Path: recoveryPath,
		Tags: []string{"product-access"}, Summary: "Preview lost shared address moves or commit one reviewed batch",
		Description:  "Requires an administrator session and the panel origin. Preview never moves a reservation. Each commit requires the current plan digest and invalidates the previous preview. Stop by omitting the next commit.",
		MaxBodyBytes: httpjson.BodyLimit, Errors: []int{400, 401, 403, 409, 413, 415, 500},
	}, func(ctx context.Context, in *sharedPoolWriteInput) (*recoveryReply, error) {
		product, ok := sharedAuthorityUUID(in.ProductID)
		change, valid := parseRecoveryChange(in.RawBody)
		if !ok || !valid {
			return nil, sharedPoolError(exitrights.ErrInvalidRequest)
		}
		ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
		defer cancel()
		view, err := recoverSharedProduct(ctx, pool, product, change)
		if err != nil {
			return nil, sharedPoolError(err)
		}
		if change.batch > 0 && p.refreshSubscriptions != nil {
			p.refreshSubscriptions()
		}
		return &recoveryReply{Body: view}, nil
	})
	path := api.OpenAPI().Paths[recoveryPath]
	path.Post = documentNodeWrite(path.Post, recoverySchema())
}

func parseRecoveryChange(raw []byte) (recoveryChange, bool) {
	f, ok := productAccessFields(raw)
	var c recoveryChange
	var action string
	if !ok || json.Unmarshal(f["action"], &action) != nil || !readSharedPoolID(f["failedAddressId"], &c.failedID) ||
		json.Unmarshal(f["expectedRevision"], &c.revision) != nil || c.revision <= 0 {
		return recoveryChange{}, false
	}
	if action == "preview" && len(f) == 3 {
		return c, true
	}
	if action != "commit" || len(f) != 5 || json.Unmarshal(f["digest"], &c.digest) != nil || len(c.digest) != 64 ||
		c.digest != strings.ToLower(c.digest) || !readSharedPoolInt(f["batchSize"], &c.batch, 25) {
		return recoveryChange{}, false
	}
	if _, err := hex.DecodeString(c.digest); err != nil {
		return recoveryChange{}, false
	}
	return c, true
}

func recoverySchema() *huma.RequestBody {
	shape := func(action string) *huma.Schema {
		obj := &huma.Schema{Type: "object", AdditionalProperties: false, Properties: map[string]*huma.Schema{
			"action":           {Type: "string", Enum: []any{action}},
			"expectedRevision": {Type: "integer", Format: "int64", Minimum: new(1.0)},
			"failedAddressId":  {Type: "string", Format: "uuid"},
		}, Required: []string{"action", "expectedRevision", "failedAddressId"}}
		if action == "commit" {
			obj.Properties["digest"] = &huma.Schema{Type: "string", Pattern: "^[0-9a-f]{64}$"}
			obj.Properties["batchSize"] = &huma.Schema{Type: "integer", Minimum: new(1.0), Maximum: new(25.0)}
			obj.Required = append(obj.Required, "digest", "batchSize")
		}
		return obj
	}
	return &huma.RequestBody{Required: true, Content: map[string]*huma.MediaType{"application/json": {Schema: &huma.Schema{OneOf: []*huma.Schema{shape("preview"), shape("commit")}}}}}
}
