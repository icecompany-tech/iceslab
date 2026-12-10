package nodecreate

import (
	"encoding/json"
	"errors"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/nodeinput"
)

// Reuse the operator recipe schema before handing stored recipe selections to
// an installer. A malformed stored record cannot authorize an installation.
func readRecipes(raw []byte) (json.RawMessage, error) {
	var records map[string]struct {
		Revision int
		Recipe   json.RawMessage
	}
	if len(raw) > 0 && json.Unmarshal(raw, &records) != nil {
		return nil, errors.New("invalid stored node recipes")
	}
	recipes := map[string]json.RawMessage{}
	for k, r := range records {
		switch k {
		case "naive", "amneziawg", "tproxy-server":
		default:
			return nil, errors.New("unknown stored recipe")
		}
		if r.Revision < 1 || len(r.Recipe) == 0 {
			return nil, errors.New("invalid stored recipe revision")
		}
		if string(r.Recipe) != "null" {
			recipes[k] = r.Recipe
		}
	}
	body, _ := json.Marshal(map[string]any{"name": "recipe", "address": "local.invalid", "coreRecipes": recipes})
	in, e := nodeinput.Parse(body)
	if e != nil {
		return nil, errors.New("invalid stored recipe selection")
	}
	out, e := json.Marshal(in.CoreRecipes)
	if e != nil {
		return nil, errors.New("encode node recipes failed")
	}
	return out, nil
}
