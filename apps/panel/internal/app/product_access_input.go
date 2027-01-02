package app

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"math"
	"unicode/utf8"

	"github.com/danielgtaylor/huma/v2"
	"github.com/google/uuid"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/contract/productaccess"
)

type productAccessInput struct {
	ID      string `path:"id"`
	RawBody []byte
}

type productAccessChange struct {
	id         uuid.UUID
	expected   int64
	bindingIDs []uuid.UUID
	assignment *productaccess.Assignment
	personal   *personalChange
	dedicated  *dedicatedChange
}

func productAccessID(raw string) (uuid.UUID, bool) {
	id, err := uuid.Parse(raw)
	return id, len(raw) == 36 && err == nil && id != uuid.Nil
}

// Decode the actual keys before scalar conversion. A duplicate, a case alias or
// a null must not become a zero version, an implicit revocation or a false deny.
func productAccessFields(raw []byte) (map[string]json.RawMessage, bool) {
	return strictOperatorFields(raw, 5)
}

func strictOperatorFields(raw []byte, limit int) (map[string]json.RawMessage, bool) {
	if !utf8.Valid(raw) {
		return nil, false
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	start, err := d.Token()
	if err != nil || start != json.Delim('{') {
		return nil, false
	}
	fields := make(map[string]json.RawMessage)
	for d.More() {
		token, err := d.Token()
		key, ok := token.(string)
		if err != nil || !ok || fields[key] != nil || len(fields) >= limit {
			return nil, false
		}
		var value json.RawMessage
		if err := d.Decode(&value); err != nil || bytes.Equal(value, []byte("null")) {
			return nil, false
		}
		fields[key] = value
	}
	end, err := d.Token()
	if err != nil || end != json.Delim('}') {
		return nil, false
	}
	_, err = d.Token()
	return fields, errors.Is(err, io.EOF)
}

func parseProductAccess(in *productAccessInput, assignment bool) (productAccessChange, bool) {
	id, ok := productAccessID(in.ID)
	if !ok {
		return productAccessChange{}, false
	}
	fields, ok := productAccessFields(in.RawBody)
	change := productAccessChange{id: id}
	if !ok || json.Unmarshal(fields["expectedVersion"], &change.expected) != nil || change.expected < 0 || change.expected == math.MaxInt64 {
		return productAccessChange{}, false
	}
	if !assignment {
		var ids []string
		if len(fields) != 2 || json.Unmarshal(fields["bindingIds"], &ids) != nil {
			return productAccessChange{}, false
		}
		seen := make(map[uuid.UUID]bool, len(ids))
		change.bindingIDs = make([]uuid.UUID, 0, len(ids))
		for _, raw := range ids {
			bindingID, ok := productAccessID(raw)
			if !ok || seen[bindingID] {
				return productAccessChange{}, false
			}
			seen[bindingID] = true
			change.bindingIDs = append(change.bindingIDs, bindingID)
		}
		return change, true
	}
	a := productaccess.Assignment{ID: id}
	var product, owner string
	user, squad := fields["userId"], fields["squadId"]
	if len(fields) != 5 || (user == nil) == (squad == nil) ||
		json.Unmarshal(fields["productId"], &product) != nil ||
		json.Unmarshal(fields["denied"], &a.Denied) != nil || json.Unmarshal(fields["revoked"], &a.Revoked) != nil {
		return productAccessChange{}, false
	}
	if a.ProductID, ok = productAccessID(product); !ok {
		return productAccessChange{}, false
	}
	target := &a.UserID
	if squad != nil {
		user, target = squad, &a.SquadID
	}
	if json.Unmarshal(user, &owner) != nil {
		return productAccessChange{}, false
	}
	if *target, ok = productAccessID(owner); !ok {
		return productAccessChange{}, false
	}
	change.assignment = &a
	return change, true
}

func productAccessSchema(assignment bool) *huma.RequestBody {
	id := &huma.Schema{Type: "string", Format: "uuid"}
	schema := &huma.Schema{
		Type: "object", AdditionalProperties: false,
		Properties: map[string]*huma.Schema{"expectedVersion": {Type: "integer", Format: "int64", Minimum: new(0.0)}},
		Required:   []string{"expectedVersion"},
	}
	if assignment {
		schema.Properties["productId"], schema.Properties["userId"], schema.Properties["squadId"] = id, id, id
		schema.Properties["denied"] = &huma.Schema{Type: "boolean"}
		schema.Properties["revoked"] = &huma.Schema{Type: "boolean"}
		schema.Required = append(schema.Required, "productId", "denied", "revoked")
		schema.OneOf = []*huma.Schema{{Required: []string{"userId"}}, {Required: []string{"squadId"}}}
	} else {
		schema.Properties["bindingIds"] = &huma.Schema{Type: "array", Items: id, UniqueItems: true}
		schema.Required = append(schema.Required, "bindingIds")
	}
	return &huma.RequestBody{Required: true, Content: map[string]*huma.MediaType{"application/json": {Schema: schema}}}
}
