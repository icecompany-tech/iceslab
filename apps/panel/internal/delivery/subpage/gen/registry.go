package gen

import (
	"fmt"
	"strings"
)

// BuildRegistry projects the neutral page, glyph, transport and label sources
// into the ordered JSON consumed by the runtime. It never reads registry.json.
func BuildRegistry(pagePath, glyphPath, transportPath, labelsPath string) ([]byte, error) {
	page, err := readOrderedFile(pagePath)
	if err != nil {
		return nil, err
	}
	glyphs, err := readOrderedFile(glyphPath)
	if err != nil {
		return nil, err
	}
	if err := ValidateGlyphCatalog(glyphs); err != nil {
		return nil, err
	}
	transport, err := readOrderedFile(transportPath)
	if err != nil {
		return nil, err
	}
	labels, err := readOrderedFile(labelsPath)
	if err != nil {
		return nil, err
	}
	apps, err := projectAppsOrdered(page)
	if err != nil {
		return nil, err
	}
	fallback, err := fallbackFormatsOrdered(transport)
	if err != nil {
		return nil, err
	}
	projectedLabels, err := projectLabelsOrdered(labels)
	if err != nil {
		return nil, err
	}
	field := func(name string) (orderedValue, error) {
		value, ok := page.field(name)
		if !ok {
			return orderedValue{}, fmt.Errorf("page catalog missing %s", name)
		}
		return value, nil
	}
	platformGlyph, err := field("platformGlyph")
	if err != nil {
		return nil, err
	}
	platformOrder, err := field("platformOrder")
	if err != nil {
		return nil, err
	}
	platformLabel, err := field("platformLabel")
	if err != nil {
		return nil, err
	}
	appMark, err := field("appMark")
	if err != nil {
		return nil, err
	}
	protocolNames, ok := transport.field("protocolNames")
	if !ok {
		return nil, fmt.Errorf("transport catalog missing protocolNames")
	}
	registry := objectValue(
		member("apps", apps),
		member("platformGlyph", platformGlyph),
		member("platformOrder", platformOrder),
		member("platformLabel", platformLabel),
		member("appMark", appMark),
		member("glyphs", glyphs),
		member("protocolNames", protocolNames),
		member("fallbackFormats", fallback),
		member("labels", projectedLabels),
	)
	return registry.MarshalCompact(), nil
}

func projectAppsOrdered(page orderedValue) (orderedValue, error) {
	clients, ok := page.field("clients")
	if !ok || clients.kind != '{' {
		return orderedValue{}, fmt.Errorf("page catalog clients missing")
	}
	apps, ok := page.field("apps")
	if !ok || apps.kind != '[' {
		return orderedValue{}, fmt.Errorf("page catalog apps missing")
	}
	out := make([]orderedValue, 0, len(apps.elems))
	seen := map[string]bool{}
	for _, app := range apps.elems {
		idValue, ok := app.field("id")
		if !ok {
			return orderedValue{}, fmt.Errorf("page app has no id")
		}
		id, ok := idValue.stringValue()
		if !ok || id == "" || seen[id] {
			return orderedValue{}, fmt.Errorf("invalid or duplicate page app %q", id)
		}
		seen[id] = true
		client, ok := clients.field(id)
		if !ok {
			return orderedValue{}, fmt.Errorf("page app %q has no client", id)
		}
		name, ok := client.field("name")
		if !ok {
			return orderedValue{}, fmt.Errorf("client %q has no name", id)
		}
		platforms, ok := client.field("platforms")
		if !ok {
			return orderedValue{}, fmt.Errorf("client %q has no platforms", id)
		}
		protocols, ok := app.field("protocols")
		if !ok {
			return orderedValue{}, fmt.Errorf("page app %q has no protocols", id)
		}
		action, ok := app.field("action")
		if !ok {
			return orderedValue{}, fmt.Errorf("page app %q has no action", id)
		}
		fields := []orderedMember{member("id", idValue), member("name", name), member("platforms", platforms)}
		if site, exists := client.field("site"); exists {
			fields = append(fields, member("site", site))
		}
		fields = append(fields, member("protocols", protocols), member("action", action))
		for _, optional := range []string{"recommended", "advanced"} {
			if value, exists := app.field(optional); exists {
				if flag, valid := value.boolValue(); valid && flag {
					fields = append(fields, member(optional, value))
				}
			}
		}
		out = append(out, objectValue(fields...))
	}
	return arrayValue(out...), nil
}

func fallbackFormatsOrdered(transport orderedValue) (orderedValue, error) {
	protocols, ok := transport.field("protocolNames")
	if !ok || protocols.kind != '[' {
		return orderedValue{}, fmt.Errorf("transport protocolNames missing")
	}
	doors, ok := transport.field("doors")
	if !ok || doors.kind != '[' {
		return orderedValue{}, fmt.Errorf("transport doors missing")
	}
	_ = doors
	subs, ok := transport.field("xraySubprotocols")
	if !ok || subs.kind != '[' {
		return orderedValue{}, fmt.Errorf("transport xraySubprotocols missing")
	}
	formatDoors, ok := transport.field("formatDoors")
	if !ok || formatDoors.kind != '{' {
		return orderedValue{}, fmt.Errorf("transport formatDoors missing")
	}
	subNames := make([]string, 0, len(subs.elems))
	for _, sub := range subs.elems {
		name, ok := sub.stringValue()
		if !ok {
			return orderedValue{}, fmt.Errorf("invalid xray subprotocol")
		}
		subNames = append(subNames, name)
	}
	out := make([]orderedMember, 0, len(protocols.elems))
	for _, protocolValue := range protocols.elems {
		protocol, ok := protocolValue.stringValue()
		if !ok {
			return orderedValue{}, fmt.Errorf("invalid protocol name")
		}
		wanted := []string{protocol}
		if protocol == "xray" {
			wanted = subNames
		}
		formats := make([]orderedValue, 0)
		for _, format := range formatDoors.members {
			if format.value.kind != '{' {
				return orderedValue{}, fmt.Errorf("format %s is not an object", format.key)
			}
			carried := false
			for _, door := range wanted {
				if cell, exists := format.value.field(door); exists {
					if flag, valid := cell.field("carried"); valid {
						if yes, valid := flag.boolValue(); valid && yes {
							carried = true
							break
						}
					}
				}
			}
			if carried {
				formats = append(formats, orderedValue{kind: 's', scalar: quote(format.key)})
			}
		}
		out = append(out, member(protocol, arrayValue(formats...)))
	}
	return orderedValue{kind: '{', members: out}, nil
}

func projectLabelsOrdered(source orderedValue) (orderedValue, error) {
	if source.kind != '{' {
		return orderedValue{}, fmt.Errorf("labels source is not an object")
	}
	out := make([]orderedMember, 0, len(source.members))
	for _, lang := range source.members {
		if lang.value.kind != '{' {
			return orderedValue{}, fmt.Errorf("labels %s is not an object", lang.key)
		}
		projected, err := projectLabelObject(lang.value)
		if err != nil {
			return orderedValue{}, fmt.Errorf("labels %s: %w", lang.key, err)
		}
		out = append(out, member(lang.key, projected))
	}
	return orderedValue{kind: '{', members: out}, nil
}

func projectLabelObject(source orderedValue) (orderedValue, error) {
	fields := make([]orderedMember, 0, len(source.members))
	hasTemplate := false
	for _, field := range source.members {
		switch field.key {
		case "stoppedCard":
			if field.value.kind != '{' {
				return orderedValue{}, fmt.Errorf("stoppedCard is not an object")
			}
			nested := make([]orderedMember, 0, len(field.value.members))
			for _, child := range field.value.members {
				if child.key != "volumeTemplate" {
					nested = append(nested, child)
				}
			}
			fields = append(fields, member(field.key, orderedValue{kind: '{', members: nested}))
		case "protocolsEmptyTemplate":
			fields = append(fields, member("protocolsEmpty", field.value))
			hasTemplate = true
		default:
			fields = append(fields, field)
		}
	}
	if !hasTemplate {
		return orderedValue{}, fmt.Errorf("protocolsEmptyTemplate missing")
	}
	return orderedValue{kind: '{', members: fields}, nil
}
func quote(value string) []byte { return []byte(fmt.Sprintf("%q", value)) }

// ValidateGlyphCatalog rejects malformed neutral artwork before generation.
func ValidateGlyphCatalog(source orderedValue) error {
	if source.kind != '{' || len(source.members) == 0 {
		return fmt.Errorf("glyph catalog is empty")
	}
	for _, glyph := range source.members {
		if glyph.value.kind != '{' {
			return fmt.Errorf("glyph %s is not an object", glyph.key)
		}
		box, ok := glyph.value.field("box")
		if !ok {
			return fmt.Errorf("glyph %s has no box", glyph.key)
		}
		if text, ok := box.stringValue(); !ok || strings.TrimSpace(text) == "" {
			return fmt.Errorf("glyph %s has invalid box", glyph.key)
		}
		body, ok := glyph.value.field("body")
		if !ok {
			return fmt.Errorf("glyph %s has no body", glyph.key)
		}
		if text, ok := body.stringValue(); !ok || text == "" {
			return fmt.Errorf("glyph %s has invalid body", glyph.key)
		}
		if ink, exists := glyph.value.field("ink"); exists && ink.kind != 's' {
			return fmt.Errorf("glyph %s has invalid ink", glyph.key)
		}
	}
	return nil
}
