package cascades

import (
	"github.com/danielgtaylor/huma/v2"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/topology/cascades/input"
)

func cascadeEnum(values []string) *huma.Schema {
	options := make([]any, len(values))
	for i, value := range values {
		options[i] = value
	}
	return &huma.Schema{Type: "string", Enum: options}
}

// The operator parser accepts both the original hop list and a path with
// multiple entries and named exits. Updates may leave the entire path intact.
func documentCascadeWrite(op *huma.Operation, create bool) *huma.Operation {
	id := &huma.Schema{Type: "string", Format: "uuid"}
	optionalID := &huma.Schema{Type: "string", Format: "uuid", Nullable: true}
	// greMtu is a new optional request property. The parser enforces its
	// relationship with underlay without adding dependencies to the old schema.
	linkParams := &huma.Schema{Type: "object", Nullable: true, AdditionalProperties: false, Properties: map[string]*huma.Schema{
		"congestion": cascadeEnum(input.Congestions()),
		"underlay":   cascadeEnum(input.Underlays()),
		"greMtu": {Type: "integer", Minimum: new(float64(input.MinGREMTU)), Maximum: new(float64(input.MaxGREMTU)),
			Description: "IPv4 GRE MTU. Requires underlay=gre. Omit to use 1400. GRE does not encrypt traffic."},
	}}
	entry := cascadeEnum(input.EntryProtocols())
	link := cascadeEnum(input.LinkProtocols())
	optionalLink := cascadeEnum(input.LinkProtocols())
	optionalLink.Nullable = true
	optionalLink.Enum = append(optionalLink.Enum, nil)
	pos := &huma.Schema{Type: "integer", Format: "int32"}
	hop := &huma.Schema{Type: "object", Required: []string{"nodeId", "position"}, Properties: map[string]*huma.Schema{
		"nodeId": id, "position": pos, "entryProtocol": entry, "linkProtocol": link,
	}}
	position := &huma.Schema{Type: "object", Required: []string{"nodeIds", "position"}, Properties: map[string]*huma.Schema{
		"nodeIds": {Type: "array", Items: id, MinItems: new(1)}, "position": pos, "entryProtocol": entry, "linkProtocol": link, "linkParams": linkParams,
	}}
	direction := &huma.Schema{Type: "object", Properties: map[string]*huma.Schema{
		"id": optionalID, "countryCode": {Type: "string", MinLength: new(2), MaxLength: new(2), Nullable: true},
		"nodeIds": {Type: "array", Items: id, Nullable: true}, "outboundId": optionalID, "linkProtocol": optionalLink, "linkParams": linkParams,
	}}
	fields := map[string]*huma.Schema{
		"name":    {Type: "string", MinLength: new(1), MaxLength: new(64)},
		"enabled": {Type: "boolean"}, "mode": cascadeEnum([]string{"chain", "balancer"}),
		"hideHopsFromSub": {Type: "boolean"}, "autoProfile": {Type: "boolean"}, "entryPolicyId": optionalID,
		"hops":       {Type: "array", Items: hop, MinItems: new(2), MaxItems: new(input.MaxHops)},
		"positions":  {Type: "array", Items: position, MinItems: new(1), MaxItems: new(input.MaxPositions)},
		"directions": {Type: "array", Items: direction, MinItems: new(1)},
	}
	body := &huma.Schema{Type: "object", Properties: fields, DependentRequired: map[string][]string{"positions": {"directions"}, "directions": {"positions"}}}
	if create {
		body.Required = []string{"name"}
		body.AnyOf = []*huma.Schema{{Required: []string{"hops"}}, {Required: []string{"positions", "directions"}}}
		fields["enabled"].Default = true
		fields["hideHopsFromSub"].Default = true
		fields["mode"].Default = "chain"
		fields["autoProfile"].Default = false
	} else {
		fields["confirmEntryChange"] = &huma.Schema{Type: "boolean"}
	}
	documented := *op
	documented.RequestBody = &huma.RequestBody{Required: true, Content: map[string]*huma.MediaType{"application/json": {Schema: body}}}
	return &documented
}
