package subpage

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"strings"
)

//go:generate node ../../../../../packages/shared/node_modules/tsx/dist/cli.mjs generate-assets.ts

//go:embed assets/page.css
var pageCSS string

//go:embed assets/qr.js
var qrScript string

//go:embed assets/client-en.js
var clientEN string

//go:embed assets/client-ru.js
var clientRU string

//go:embed assets/registry.json
var registryJSON []byte

func clientScript(v View) string {
	script := clientEN
	if v.Lang == "ru" {
		script = clientRU
	}
	var value bytes.Buffer
	encoder := json.NewEncoder(&value)
	encoder.SetEscapeHTML(false)
	_ = encoder.Encode(v.SubURL) // A string is always encodable.
	// Protect the script's closing tag while keeping the ordinary URL spelling.
	literal := strings.ReplaceAll(strings.TrimSuffix(value.String(), "\n"), "<", `\u003c`)
	return strings.Replace(script, `"__SUBPAGE_URL__"`, literal, 1)
}
