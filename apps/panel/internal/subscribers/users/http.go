package users

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/google/uuid"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/httpjson"
)

// rawQuery keeps the query as the request carried it: zod tells an empty value from
// an absent one, and huma's binding does not.
type rawQuery struct{ query url.Values }

// Resolve reads the query off the request.
func (q *rawQuery) Resolve(ctx huma.Context) []error {
	q.query = httpjson.ParseQuery(ctx.URL().RawQuery)
	return nil
}

type listInput struct{ rawQuery }

type listOutput struct{ Body Page }

type tagsBody struct {
	Tags []string `json:"tags"`
}

type tagsOutput struct{ Body tagsBody }

type oneInput struct {
	ID string `path:"id"`
}

type cardOutput struct{ Body Card }

type usageInput struct {
	rawQuery
	ID string `path:"id"`
}

type usageOutput struct{ Body Usage }

func usageDate(q url.Values, field string, c *httpjson.Check) string {
	values := q[field]
	switch len(values) {
	case 0:
		return ""
	case 1:
		c.ISODate(field, values[0])
		return values[0]
	default:
		c.Issue(map[string]any{"expected": "string", "code": "invalid_type", "path": []string{field},
			"message": "Invalid input: expected string, received array"})
		return ""
	}
}

type foundOutput struct{ Body Found }

type userOutput struct{ Body User }

type telegramInput struct {
	TelegramID string `path:"telegramId"`
}

type usernameInput struct {
	Username string `path:"username"`
}

type tokenInput struct {
	Token string `path:"token"`
}

type emailInput struct {
	Email string `path:"email"`
}

func statuses() []string { return []string{"active", "disabled", "expired", "limited"} }

func sorts() []string {
	return []string{"username", "createdAt", "expireAt", "traffic", "lastOnline", "firstConnected", "lifetimeTraffic"}
}

func builtInPresets() []string { return []string{"proxy-all", "ru-split", "cn-split"} }

// readFilter is ListUsersQuerySchema (users.schemas.ts:164-247), field by field in
// its order, every issue reported.
func readFilter(q url.Values) (Filter, *kernel.Refusal) {
	var c httpjson.Check
	f := Filter{Page: 1, Limit: 50, Sort: "username", Order: "asc"}
	has := func(k string) (string, bool) {
		if !q.Has(k) {
			return "", false
		}
		return strings.Join(q[k], ","), true
	}
	maxLimit := 500.0
	if v, ok := has("page"); ok {
		if n, good := c.Number("page", v, httpjson.NumberRules{Int: true, Positive: true}); good {
			f.Page = int64(n)
		}
	}
	if v, ok := has("limit"); ok {
		if n, good := c.Number("limit", v, httpjson.NumberRules{Int: true, Positive: true, Max: &maxLimit}); good {
			f.Limit = int(n)
		}
	}
	if v, ok := has("status"); ok && c.Enum("status", v, statuses()) {
		f.Status = &v
	}
	if v, ok := queryString(&c, q, "search"); ok && c.Length("search", v, 1, 64) {
		f.Search = &v
		if len(v) <= 19 && allDigits(v) {
			if n, err := strconv.ParseInt(v, 10, 64); err == nil {
				f.SearchTelegram = &n
			}
		}
	}
	if v, ok := queryString(&c, q, "groupId"); ok && c.PermissiveUUID("groupId", v) {
		id := uuid.MustParse(v)
		f.GroupID = &id
	}
	if v, ok := queryString(&c, q, "tag"); ok && c.Length("tag", v, 1, 64) {
		f.Tag = &v
	}
	if v, ok := has("routingPreset"); ok {
		readRouting(&c, &f, v)
	}
	if v, ok := has("nodeId"); ok {
		if len(q["nodeId"]) > 1 {
			// Both the string schema and the literal reject an array.
			c.Issue(map[string]any{"code": "invalid_union", "path": []string{"nodeId"}, "message": "Invalid input", "errors": []any{
				[]any{arrayStringIssue([]string{})},
				[]any{map[string]any{"code": "invalid_value", "values": []string{"none"}, "path": []string{}, "message": `Invalid input: expected "none"`}},
			}})
		} else if v == "none" {
			f.NoNode = true
		} else if c.PermissiveUUID("nodeId", v) {
			id := uuid.MustParse(v)
			f.NodeID = &id
		}
	}
	if v, ok := has("online"); ok && c.Enum("online", v, []string{"online", "offline", "never"}) {
		f.Online = v
	}
	f.ExpiresBefore = date(&c, q, "expiresBefore")
	f.ExpiresAfter = date(&c, q, "expiresAfter")
	f.HasExpiry = yesNo(&c, q, "hasExpiry", "yes", "no")
	f.Limited = yesNo(&c, q, "trafficLimit", "limited", "unlimited")
	f.UsedOver = bytes(&c, q, "usedOver")
	f.UsedUnder = bytes(&c, q, "usedUnder")
	if v, ok := has("deviceLimit"); ok && c.Enum("deviceLimit", v, []string{"set", "unlimited", "unset"}) {
		f.DeviceLimit = &v
	}
	f.TelegramLinked = yesNo(&c, q, "telegram", "linked", "none")
	f.EmailSet = yesNo(&c, q, "email", "set", "none")
	f.Revoked = yesNo(&c, q, "revoked", "yes", "no")
	f.HasTag = yesNo(&c, q, "hasTag", "yes", "no")
	f.CreatedBefore = date(&c, q, "createdBefore")
	f.CreatedAfter = date(&c, q, "createdAfter")
	f.FirstBefore = date(&c, q, "firstConnectedBefore")
	f.FirstAfter = date(&c, q, "firstConnectedAfter")
	if v, ok := has("sort"); ok && c.Enum("sort", v, sorts()) {
		f.Sort = v
	}
	if v, ok := has("order"); ok && c.Enum("order", v, []string{"asc", "desc"}) {
		f.Order = v
	}
	return f, c.Refusal()
}

// A repeated scalar arrives as an array in Fastify. Coercing schemas stringify
// that array, whereas z.string() refuses it even when the values match.
func queryString(c *httpjson.Check, q url.Values, field string) (string, bool) {
	values := q[field]
	if len(values) > 1 {
		c.Issue(arrayStringIssue([]string{field}))
		return "", false
	}
	return q.Get(field), len(values) == 1
}

func arrayStringIssue(path []string) map[string]any {
	return map[string]any{"expected": "string", "code": "invalid_type", "path": path, "message": "Invalid input: expected string, received array"}
}

// readRouting is z.union([z.enum(ROUTING_PRESET_IDS), z.literal('any'), z.literal('none')]).
func readRouting(c *httpjson.Check, f *Filter, v string) {
	switch v {
	case "any", "none":
		set := v == "any"
		f.RoutingSet = &set
		return
	}
	for _, p := range builtInPresets() {
		if p == v {
			f.RoutingPreset = &v
			return
		}
	}
	issues := []any{
		[]any{map[string]any{
			"code": "invalid_value", "values": builtInPresets(), "path": []string{},
			"message": `Invalid option: expected one of "proxy-all"|"ru-split"|"cn-split"`,
		}},
		[]any{map[string]any{"code": "invalid_value", "values": []string{"any"}, "path": []string{}, "message": `Invalid input: expected "any"`}},
		[]any{map[string]any{"code": "invalid_value", "values": []string{"none"}, "path": []string{}, "message": `Invalid input: expected "none"`}},
	}
	c.Issue(map[string]any{"code": "invalid_union", "errors": issues, "path": []string{"routingPreset"}, "message": "Invalid input"})
}

func yesNo(c *httpjson.Check, q url.Values, field, yes, no string) *bool {
	if !q.Has(field) {
		return nil
	}
	v := strings.Join(q[field], ",")
	if !c.Enum(field, v, []string{yes, no}) {
		return nil
	}
	b := v == yes
	return &b
}

func date(c *httpjson.Check, q url.Values, field string) *time.Time {
	if !q.Has(field) {
		return nil
	}
	t, ok := c.Date(field, strings.Join(q[field], ","))
	if !ok {
		return nil
	}
	t = t.Truncate(time.Millisecond)
	return &t
}

func bytes(c *httpjson.Check, q url.Values, field string) *int64 {
	if !q.Has(field) {
		return nil
	}
	n, ok := c.Number(field, strings.Join(q[field], ","), httpjson.NumberRules{Int: true, NonNegative: true})
	if !ok {
		return nil
	}
	v := int64(n)
	return &v
}

func allDigits(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

func pathID(raw string) (uuid.UUID, error) {
	id, refusal := httpjson.ParseUUID("id", raw)
	if refusal != nil {
		return uuid.UUID{}, badInputAnswer(refusal)
	}
	return id, nil
}

// codeOnly answers a refusal 404 with the code alone, as the lookups and /usage did.
func codeOnly(err error) error {
	var r *kernel.Refusal
	if errors.As(err, &r) {
		return &httpjson.Answer{Status: http.StatusNotFound, Body: map[string]any{"error": r.Code}}
	}
	return err
}

func badRequest(c *httpjson.Check) error {
	if r := c.Refusal(); r != nil {
		return badInputAnswer(r)
	}
	return nil
}

func badInputAnswer(r *kernel.Refusal) *httpjson.Answer {
	return httpjson.Refused(http.StatusBadRequest, r)
}

// The runtime parser reads raw values to preserve repeats and explicit empties.
// Describe the same query fields on the generated operation.
func rosterParameters() []*huma.Param {
	fields := []string{
		"page", "limit", "status", "search", "groupId", "tag", "routingPreset", "nodeId", "online",
		"expiresBefore", "expiresAfter", "hasExpiry", "trafficLimit", "usedOver", "usedUnder",
		"deviceLimit", "telegram", "email", "revoked", "hasTag", "createdBefore", "createdAfter",
		"firstConnectedBefore", "firstConnectedAfter", "sort", "order",
	}
	params := make([]*huma.Param, 0, len(fields))
	for _, field := range fields {
		params = append(params, httpjson.StringParam(field, false))
	}
	return params
}

// Register adds the routes, at the old addresses.
func Register(api huma.API, r *HTTPReader) {
	huma.Register(api, huma.Operation{
		OperationID: "listUsers", Method: http.MethodGet, Path: "/api/users", Parameters: rosterParameters(),
		Summary: "A page of the roster", Tags: []string{"users"},
	}, func(ctx context.Context, in *listInput) (*listOutput, error) {
		f, refusal := readFilter(in.query)
		if refusal != nil {
			return nil, badInputAnswer(refusal)
		}
		page, err := r.List(ctx, f)
		if err != nil {
			return nil, err
		}
		return &listOutput{Body: page}, nil
	})
	huma.Register(api, huma.Operation{
		OperationID: "listUserTags", Method: http.MethodGet, Path: "/api/users/tags",
		Summary: "The tags in use", Tags: []string{"users"},
	}, func(ctx context.Context, _ *struct{}) (*tagsOutput, error) {
		tags, err := r.Tags(ctx)
		if err != nil {
			return nil, err
		}
		return &tagsOutput{Body: tagsBody{Tags: tags}}, nil
	})
	huma.Register(api, huma.Operation{
		OperationID: "getUser", Method: http.MethodGet, Path: "/api/users/{id}",
		Summary: "One user, with the nodes they linger on", Tags: []string{"users"},
	}, func(ctx context.Context, in *oneInput) (*cardOutput, error) {
		id, err := pathID(in.ID)
		if err != nil {
			return nil, err
		}
		card, err := r.Get(ctx, id)
		if rf := (*kernel.Refusal)(nil); errors.As(err, &rf) && rf.Code == CodeNotFound {
			return nil, httpjson.MissingID("User", in.ID)
		}
		if err != nil {
			return nil, err
		}
		return &cardOutput{Body: card}, nil
	})
	huma.Register(api, huma.Operation{
		OperationID: "getUserUsage", Method: http.MethodGet, Path: "/api/users/{id}/usage",
		Summary: "A user's traffic by day", Tags: []string{"users"},
		Parameters: []*huma.Param{
			httpjson.StringParam("start", false), httpjson.StringParam("end", false), httpjson.StringParam("byNode", false),
		},
	}, func(ctx context.Context, in *usageInput) (*usageOutput, error) {
		id, err := pathID(in.ID)
		if err != nil {
			return nil, err
		}
		var c httpjson.Check
		start := usageDate(in.query, "start", &c)
		end := usageDate(in.query, "end", &c)
		byNode := false
		if values := in.query["byNode"]; len(values) > 0 {
			value := ""
			if len(values) == 1 {
				value = values[0]
			}
			c.Enum("byNode", value, []string{"true", "false"})
			byNode = value == "true"
		}
		if err := badRequest(&c); err != nil {
			return nil, err
		}
		u, err := r.Usage(ctx, id, start, end, byNode)
		if err != nil {
			return nil, codeOnly(err)
		}
		// Fastify echoes the validated path spelling, including uppercase UUIDs.
		u.UserID = in.ID
		return &usageOutput{Body: u}, nil
	})
}

// RegisterLookups adds the lookups by natural key. They go on a router of their own:
// /api/users/by-email/{email} and /api/users/{id}/usage both match
// /api/users/by-email/usage, Go's router refuses the pair, and the old one answered
// such a path with the lookup, its static segment first.
func RegisterLookups(api huma.API, r *HTTPReader) {
	huma.Register(api, huma.Operation{
		OperationID: "findUsersByTelegramID", Method: http.MethodGet, Path: "/api/users/by-telegram-id/{telegramId}",
		Summary: "Every user of a telegram id", Tags: []string{"users"},
	}, func(ctx context.Context, in *telegramInput) (*foundOutput, error) {
		var c httpjson.Check
		c.Regex("telegramId", in.TelegramID, `^\d+$`, "telegram id must be digits")
		if err := badRequest(&c); err != nil {
			return nil, err
		}
		// BigInt takes any length; past int8 the old backend failed in the base.
		n, err := strconv.ParseInt(in.TelegramID, 10, 64)
		if err != nil {
			return nil, huma.Error500InternalServerError("telegram id out of range")
		}
		found, err := r.FindMany(ctx, Where{TelegramID: &n})
		if err != nil {
			return nil, err
		}
		return &foundOutput{Body: found}, nil
	})
	huma.Register(api, huma.Operation{
		OperationID: "findUserByUsername", Method: http.MethodGet, Path: "/api/users/by-username/{username}",
		Summary: "The live user with a username", Tags: []string{"users"},
	}, func(ctx context.Context, in *usernameInput) (*userOutput, error) {
		return findOne(ctx, r, "username", in.Username, 1, 64, Where{Username: &in.Username})
	})
	huma.Register(api, huma.Operation{
		OperationID: "findUserBySubscriptionToken", Method: http.MethodGet, Path: "/api/users/by-subscription-token/{token}",
		Summary: "The live user with a subscription token", Tags: []string{"users"},
	}, func(ctx context.Context, in *tokenInput) (*userOutput, error) {
		return findOne(ctx, r, "token", in.Token, 8, 64, Where{Token: &in.Token})
	})
	huma.Register(api, huma.Operation{
		OperationID: "findUsersByEmail", Method: http.MethodGet, Path: "/api/users/by-email/{email}",
		Summary: "Every user with an email", Tags: []string{"users"},
	}, func(ctx context.Context, in *emailInput) (*foundOutput, error) {
		var c httpjson.Check
		c.Length("email", in.Email, 3, 255)
		if err := badRequest(&c); err != nil {
			return nil, err
		}
		found, err := r.FindMany(ctx, Where{Email: &in.Email})
		if err != nil {
			return nil, err
		}
		return &foundOutput{Body: found}, nil
	})
}

func findOne(ctx context.Context, r *HTTPReader, field, value string, minLen, maxLen int, w Where) (*userOutput, error) {
	var c httpjson.Check
	c.Length(field, value, minLen, maxLen)
	if err := badRequest(&c); err != nil {
		return nil, err
	}
	u, err := r.FindOne(ctx, w)
	if err != nil {
		return nil, codeOnly(err)
	}
	return &userOutput{Body: u}, nil
}
