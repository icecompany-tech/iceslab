package profilehistory

import (
	"maps"
)

func keepOmittedKeys(c any, old map[string]any) any {
	m, ok := c.(map[string]any)
	if !ok {
		return c
	}
	out := maps.Clone(m)
	for _, k := range []string{"obfsPassword", "tlsKey", "realityPrivateKey", "serverPrivateKey", "serverPsk", "ssPassword"} {
		if _, ok := out[k]; ok {
			continue
		}
		if saved, ok := old[k]; ok {
			out[k] = saved
		}
	}
	return out
}
