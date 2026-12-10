package corereleases

import (
	"encoding/json"
	"fmt"
	"slices"
)

type storedRun struct {
	At       string       `json:"at"`
	Releases []runVersion `json:"releases"`
}
type runVersion struct {
	Version string `json:"version"`
	Assets  []obj  `json:"assets"`
}

// The catalog exposes the fields defined by runSchema. Never forward an
// unprojected JSON object saved by an older publisher or manual import.
func projectRun(raw []byte) (*storedRun, error) {
	if len(raw) == 0 || string(raw) == "null" {
		return nil, nil
	}
	var s obj
	if json.Unmarshal(raw, &s) != nil {
		return nil, invalid("")
	}
	at, ok := s["at"].(string)
	if !ok {
		return nil, invalid("at")
	}
	rs, ok := s["releases"].([]any)
	if !ok {
		return nil, invalid("releases")
	}
	out := &storedRun{At: at, Releases: []runVersion{}}
	for i, r := range rs {
		path := fmt.Sprintf("releases.%d", i)
		m, ok := r.(map[string]any)
		if !ok {
			return nil, invalid(path)
		}
		v, ok := m["version"].(string)
		if !ok || !validateVersion(v) {
			return nil, invalid(path + ".version")
		}
		as, ok := m["assets"].([]any)
		if !ok {
			return nil, invalid(path + ".assets")
		}
		rv := runVersion{v, []obj{}}
		for j, asset := range as {
			prefix := fmt.Sprintf("%s.assets.%d", path, j)
			a, ok := asset.(map[string]any)
			if !ok {
				return nil, invalid(prefix)
			}
			k, ok := a["arch"].(string)
			if !ok || !slices.Contains(arches, k) {
				return nil, invalid(prefix + ".arch")
			}
			file, ok := a["file"].(string)
			if !ok {
				return nil, invalid(prefix + ".file")
			}
			out := obj{"arch": k, "file": file}
			if u, ok := a["url"]; ok {
				x, y := u.(string)
				if !y {
					return nil, invalid(prefix + ".url")
				}
				out["url"] = x
			}
			b, ok := a["verified"].(bool)
			if !ok {
				return nil, invalid(prefix + ".verified")
			}
			out["verified"] = b
			issue, ok := a["issue"]
			if !ok {
				return nil, invalid(prefix + ".issue")
			}
			if issue != nil {
				if _, valid := issue.(string); !valid {
					return nil, invalid(prefix + ".issue")
				}
			}
			out["issue"] = issue
			rv.Assets = append(rv.Assets, out)
		}
		out.Releases = append(out.Releases, rv)
	}
	return out, nil
}
