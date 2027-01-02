package bindings

import (
	"encoding/json"
	"errors"
	"fmt"
)

var (
	ErrProfileNotFound = errors.New("profile not found")
	ErrNodeNotFound    = errors.New("node not found")
)

type PortConflict struct {
	Port      int32
	Transport string
	Name      string
}

func (e *PortConflict) Error() string {
	return fmt.Sprintf("port %d/%s is already used by profile %q", e.Port, e.Transport, e.Name)
}

func bindingTransport(protocol string, config []byte, overrides map[string]any) string {
	merged, err := mergedProfileConfig(config, overrides)
	if err != nil {
		return "tcp"
	}
	var base map[string]any
	_ = json.Unmarshal(merged, &base)
	network, _ := base["network"].(string)
	if (protocol == "xray" && network == "kcp") || protocol == "hysteria" || protocol == "amneziawg" || protocol == "tuic" {
		return "udp"
	}
	return "tcp"
}

func mergedProfileConfig(config []byte, overrides map[string]any) ([]byte, error) {
	var base map[string]any
	if err := json.Unmarshal(config, &base); err != nil || base == nil {
		return nil, errors.New("invalid stored profile configuration")
	}
	for key, value := range overrides {
		base[key] = value
	}
	merged, err := json.Marshal(base)
	if err != nil {
		return nil, fmt.Errorf("encode merged profile configuration: %w", err)
	}
	return merged, nil
}
