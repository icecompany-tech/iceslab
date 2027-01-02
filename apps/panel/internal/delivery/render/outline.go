package render

import "strings"

// BuildOutline returns the single Shadowsocks object requested by an Outline key.
// An older key can still select by exact display name; endpoint IDs take precedence.
func BuildOutline(endpoints []ConfigEndpoint, node string) (string, error) {
	var selected *ConfigEndpoint
	for i := range endpoints {
		e := &endpoints[i]
		if e.Protocol != "shadowsocks" || strings.HasPrefix(e.Method, "2022-") {
			continue
		}
		if node == "" || configEndpointID(*e) == node {
			selected = e
			break
		}
		if selected == nil && e.Link.Name == node {
			selected = e
		}
	}
	if selected == nil {
		return "", nil
	}
	return encodeFrameObject(frameObject{
		{"server", selected.Link.Host},
		{"server_port", selected.Link.Port},
		{"method", selected.Method},
		{"password", selected.Password},
	})
}
