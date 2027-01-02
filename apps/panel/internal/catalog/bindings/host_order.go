package bindings

import (
	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/httpjson"
)

type orderedHost struct {
	ID                  uuid.UUID `json:"id"`
	BindingID           uuid.UUID `json:"bindingId"`
	Remark              string    `json:"remark"`
	Priority            int32     `json:"priority"`
	Enabled             bool      `json:"enabled"`
	AddressOverride     *string   `json:"addressOverride"`
	PortOverride        *int32    `json:"portOverride"`
	SniOverride         *string   `json:"sniOverride"`
	HostHeaderOverride  *string   `json:"hostHeaderOverride"`
	PathOverride        *string   `json:"pathOverride"`
	FingerprintOverride *string   `json:"fingerprintOverride"`
	Alpn                []string  `json:"alpn"`
	AllowInsecure       bool      `json:"allowInsecure"`
	SecurityLayer       string    `json:"securityLayer"`
	DisableForFormats   []string  `json:"disableForFormats"`
	ServerDescription   *string   `json:"serverDescription"`
	IsHidden            bool      `json:"isHidden"`
	CreatedAt           string    `json:"createdAt"`
	UpdatedAt           string    `json:"updatedAt"`
}

type missingHost struct{ id string }

func (e *missingHost) Error() string { return "Host " + e.id + " not found" }

type reorderedHosts struct {
	Body struct {
		Hosts []orderedHost `json:"hosts"`
	}
}

func hostOrderIDs(value any) ([]uuid.UUID, []string, *httpjson.Answer) {
	var c httpjson.Check
	obj, ok := value.(map[string]any)
	if !ok {
		c.Issue(httpjson.BodyTypeIssue("object", []any{}, value))
		return nil, nil, httpjson.Refused(400, c.Refusal())
	}
	v, ok := obj["hostIds"]
	if !ok {
		v = httpjson.AbsentBody{}
	}
	list, ok := v.([]any)
	if !ok {
		c.Issue(httpjson.BodyTypeIssue("array", []any{"hostIds"}, v))
		return nil, nil, httpjson.Refused(400, c.Refusal())
	}
	if len(list) > 64 {
		c.Issue(map[string]any{"origin": "array", "code": "too_big", "maximum": 64, "inclusive": true, "path": []string{"hostIds"}, "message": "Too big: expected array to have <=64 items"})
		return nil, nil, httpjson.Refused(400, c.Refusal())
	}
	ids := make([]uuid.UUID, 0, len(list))
	raw := make([]string, 0, cap(ids))
	for i, v := range list {
		path := []any{"hostIds", i}
		s, ok := v.(string)
		if !ok {
			c.Issue(httpjson.BodyTypeIssue("string", path, v))
			continue
		}
		id, bad := httpjson.ParseUUID("hostIds", s)
		if bad != nil {
			issue := bad.Fields["issues"].([]any)[0].(map[string]any)
			issue["path"] = path
			c.Issue(issue)
			continue
		}
		ids = append(ids, id)
		raw = append(raw, s)
	}
	if len(list) == 0 {
		c.Issue(map[string]any{"origin": "array", "code": "too_small", "minimum": 1, "inclusive": true, "path": []string{"hostIds"}, "message": "Too small: expected array to have >=1 items"})
	}
	if r := c.Refusal(); r != nil {
		return nil, nil, httpjson.Refused(400, r)
	}
	return ids, raw, nil
}
