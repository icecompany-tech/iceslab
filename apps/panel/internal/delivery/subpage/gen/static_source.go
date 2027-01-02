// Package gen reads the neutral source arrays used by the subscription page
// asset adapters. It is intentionally separate from the embedded runtime
// assets until the Go generator has reached full parity.
package gen

import (
	"encoding/json"
	"fmt"
	"os"
	"strconv"
	"strings"
)

const (
	qrSidePxPlaceholder    = "__QR_SIDE_PX_FUNCTION__"
	qrPerModulePlaceholder = "__QR_PER_MODULE__"
	qrMinPxPlaceholder     = "__QR_MIN_PX__"
	qrMaxPxPlaceholder     = "__QR_MAX_PX__"
)

// QRDrawerSource is the neutral build-time template for the part of qr.js
// that draws codes. The encoder itself remains in qrcodegen-min.json.
type QRDrawerSource struct {
	SidePxFunction string   `json:"sidePxFunction"`
	PerModule      int      `json:"perModule"`
	MinPx          int      `json:"minPx"`
	MaxPx          int      `json:"maxPx"`
	DrawerLines    []string `json:"drawerLines"`
	LicenseLines   []string `json:"licenseLines"`
}

// PageScriptSource is the shared client-script template. Localized labels are
// supplied by the caller so Go does not maintain a second translation table.
type PageScriptSource struct {
	WithProtocolsFunction string   `json:"withProtocolsFunction"`
	NoTransfer            []string `json:"noTransfer"`
	ProtocolOrder         []string `json:"protocolOrder"`
	TemplateLines         []string `json:"templateLines"`
}

// PageScriptLocale is the small localized surface used by the template.
type PageScriptLocale struct {
	Copied  string
	HideAll string
	ShowAll string
}

// Read loads and validates one neutral source array. It does not touch
// runtime assets and is suitable for a later Go generator.
func Read(path string) ([]string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read subpage static source: %w", err)
	}
	var lines []string
	if err := json.Unmarshal(data, &lines); err != nil {
		return nil, fmt.Errorf("decode subpage static source: %w", err)
	}
	if len(lines) < 2 {
		return nil, fmt.Errorf("subpage static source has incomplete array")
	}
	return lines, nil
}

// ReadQRDrawer loads and validates the QR drawer template and its preserved
// license text. It is intentionally independent from the runtime embed.
func ReadQRDrawer(path string) (QRDrawerSource, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return QRDrawerSource{}, fmt.Errorf("read QR drawer source: %w", err)
	}
	var source QRDrawerSource
	if err := json.Unmarshal(data, &source); err != nil {
		return QRDrawerSource{}, fmt.Errorf("decode QR drawer source: %w", err)
	}
	if source.SidePxFunction == "" || source.PerModule <= 0 || source.MinPx <= 0 || source.MaxPx < source.MinPx || len(source.DrawerLines) < 2 || len(source.LicenseLines) < 2 {
		return QRDrawerSource{}, fmt.Errorf("QR drawer source is incomplete")
	}
	return source, nil
}

// ReadPageScript loads the neutral pageScript template without parsing any TS
// source or executable JavaScript.
func ReadPageScript(path string) (PageScriptSource, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return PageScriptSource{}, fmt.Errorf("read page script source: %w", err)
	}
	var source PageScriptSource
	if err := json.Unmarshal(data, &source); err != nil {
		return PageScriptSource{}, fmt.Errorf("decode page script source: %w", err)
	}
	if source.WithProtocolsFunction == "" || len(source.NoTransfer) == 0 || len(source.ProtocolOrder) == 0 || len(source.TemplateLines) < 2 {
		return PageScriptSource{}, fmt.Errorf("page script source is incomplete")
	}
	return source, nil
}

// RenderQRScript combines qrcodegen-min with the drawer template without
// evaluating or copying a ready-made qr.js asset.
func RenderQRScript(qrcodegen string, source QRDrawerSource) (string, error) {
	if qrcodegen == "" {
		return "", fmt.Errorf("QR encoder source is empty")
	}
	drawer := strings.NewReplacer(
		qrSidePxPlaceholder, source.SidePxFunction,
		qrPerModulePlaceholder, strconv.Itoa(source.PerModule),
		qrMinPxPlaceholder, strconv.Itoa(source.MinPx),
		qrMaxPxPlaceholder, strconv.Itoa(source.MaxPx),
	).Replace(JoinLF(source.DrawerLines))
	if strings.Contains(drawer, "__QR_") {
		return "", fmt.Errorf("QR drawer source has unresolved placeholder")
	}
	return qrcodegen + "\n" + drawer, nil
}

// RenderQRLicense reconstructs the preserved license asset exactly.
func RenderQRLicense(source QRDrawerSource) string {
	return JoinLF(source.LicenseLines)
}

func jsonLiteral(value any) (string, error) {
	var b strings.Builder
	encoder := json.NewEncoder(&b)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(value); err != nil {
		return "", fmt.Errorf("encode page script value: %w", err)
	}
	return strings.ReplaceAll(strings.TrimSuffix(b.String(), "\n"), "<", `\u003c`), nil
}

// RenderPageScript renders the same client script as the TS adapter. It uses
// JSON literals for dynamic values and escapes '<' for safe inline embedding.
func RenderPageScript(source PageScriptSource, locale PageScriptLocale, subURL string) (string, error) {
	values := []struct {
		marker string
		value  any
		all    bool
		raw    bool
	}{
		{marker: "__PAGE_SUB_URL_JSON__", value: subURL},
		{marker: "__PAGE_NO_TRANSFER_JSON__", value: source.NoTransfer},
		{marker: "__PAGE_COPIED_JSON__", value: locale.Copied, all: true},
		{marker: "__PAGE_HIDE_ALL_JSON__", value: locale.HideAll},
		{marker: "__PAGE_SHOW_ALL_JSON__", value: locale.ShowAll},
		{marker: "__PAGE_PROTOCOL_ORDER_JSON__", value: source.ProtocolOrder},
		{marker: "__PAGE_WITH_PROTOCOLS_FUNCTION__", value: source.WithProtocolsFunction, raw: true},
	}
	script := JoinLF(source.TemplateLines)
	for _, item := range values {
		literal := ""
		if item.raw {
			literal = item.value.(string)
		} else {
			var err error
			literal, err = jsonLiteral(item.value)
			if err != nil {
				return "", err
			}
		}
		if !strings.Contains(script, item.marker) {
			return "", fmt.Errorf("page script marker %q is missing", item.marker)
		}
		if item.all {
			script = strings.ReplaceAll(script, item.marker, literal)
		} else {
			script = strings.Replace(script, item.marker, literal, 1)
		}
	}
	if strings.Contains(script, "__PAGE_") {
		return "", fmt.Errorf("page script has unresolved marker")
	}
	return script, nil
}

// JoinLF reconstructs a source fragment exactly, including an intentional
// terminal newline represented by an empty final array item.
func JoinLF(lines []string) string {
	return strings.Join(lines, "\n")
}
