package gen

import (
	"encoding/json"
	"fmt"
	"os"
)

// ReadLabelSource reads the neutral RU/EN label data. It deliberately does
// not read registry.json: the registry is a generated consumer of this source.
func ReadLabelSource(path string) (map[string]map[string]any, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read subpage labels: %w", err)
	}
	var source map[string]map[string]any
	if err := json.Unmarshal(data, &source); err != nil {
		return nil, fmt.Errorf("decode subpage labels: %w", err)
	}
	if len(source) == 0 {
		return nil, fmt.Errorf("subpage labels are empty")
	}
	return source, nil
}

// ProjectLabels converts the neutral source into the JSON shape consumed by
// the Go registry/client projection. Function templates are materialized as
// protocolsEmpty and volumeTemplate is intentionally omitted, matching
// JSON.stringify on the original TS Labels object.
func ProjectLabels(source map[string]map[string]any) (map[string]map[string]any, error) {
	projected := make(map[string]map[string]any, len(source))
	for lang, data := range source {
		copyData := cloneMap(data)
		stoppedValue, ok := copyData["stoppedCard"].(map[string]any)
		if !ok {
			return nil, fmt.Errorf("labels %s has no stoppedCard", lang)
		}
		stopped := cloneMap(stoppedValue)
		delete(stopped, "volumeTemplate")
		copyData["stoppedCard"] = stopped
		template, ok := copyData["protocolsEmptyTemplate"].(string)
		if !ok || template == "" {
			return nil, fmt.Errorf("labels %s has no protocolsEmptyTemplate", lang)
		}
		delete(copyData, "protocolsEmptyTemplate")
		copyData["protocolsEmpty"] = template
		projected[lang] = copyData
	}
	return projected, nil
}

// PageScriptLocaleFromLabels reads the three localized labels needed by the
// client script without maintaining a second translation table in Go.
func PageScriptLocaleFromLabels(labels map[string]any) (PageScriptLocale, error) {
	read := func(key string) (string, error) {
		value, ok := labels[key].(string)
		if !ok {
			return "", fmt.Errorf("labels missing %s", key)
		}
		return value, nil
	}
	copied, err := read("copied")
	if err != nil {
		return PageScriptLocale{}, err
	}
	hideAll, err := read("hideAll")
	if err != nil {
		return PageScriptLocale{}, err
	}
	showAll, err := read("showAll")
	if err != nil {
		return PageScriptLocale{}, err
	}
	return PageScriptLocale{Copied: copied, HideAll: hideAll, ShowAll: showAll}, nil
}

func cloneMap(input map[string]any) map[string]any {
	copyData := make(map[string]any, len(input))
	for key, value := range input {
		copyData[key] = value
	}
	return copyData
}
