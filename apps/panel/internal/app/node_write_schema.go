package app

import (
	"strings"

	"github.com/danielgtaylor/huma/v2"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/nodeinput"
)

// Middleware consumes JSON before the Huma handler runs. Document the required
// body on a copy so Huma does not try to read the empty stream again.
func documentNodeWrite(op *huma.Operation, body *huma.RequestBody) *huma.Operation {
	documented := *op
	documented.RequestBody = body
	return &documented
}

func nodeWriteBody(create bool) *huma.RequestBody {
	enum := func(names string) []any {
		var values []any
		for _, name := range strings.Fields(names) {
			values = append(values, name)
		}
		return values
	}
	versions := &huma.Schema{Type: "object", Nullable: !create, AdditionalProperties: false, Properties: map[string]*huma.Schema{}}
	for _, key := range strings.Fields(nodeinput.Components) {
		versions.Properties[key] = &huma.Schema{AnyOf: []*huma.Schema{
			{Type: "string", Nullable: !create, MinLength: new(1), MaxLength: new(64)},
			{Type: "string", Pattern: nodeinput.CatalogVersionPattern},
		}}
	}
	weight := &huma.Schema{Type: "integer", Nullable: true, Minimum: new(1.0), Maximum: new(float64(nodeinput.MaxUsersLimit)), Description: "Relative node weight for user distribution. Null selects the default weight of 500."}
	multiplier := &huma.Schema{Type: "number", Minimum: new(0.0), Maximum: new(100.0), MultipleOf: new(0.1), Description: "Traffic charged to a user per unit of traffic on this node. Zero makes usage free."}
	fields := map[string]*huma.Schema{
		"name":                  {Type: "string", Pattern: nodeNamePattern.String()},
		"address":               {Type: "string", MinLength: new(3), MaxLength: new(255), Pattern: `^[a-zA-Z0-9.-]+(:[0-9]{1,5})?$`, Description: "Host with an optional port from 1 to 65535."},
		"countryCode":           {Type: "string", Pattern: nodeCountryPattern.String(), Nullable: true},
		"domain":                {Type: "string", Pattern: nodeDomainPattern.String(), Nullable: true},
		"regionId":              {Type: "string", Format: "uuid", Nullable: true},
		"maxUsers":              weight,
		"consumptionMultiplier": multiplier,
		"hardening": {Type: "object", Nullable: true, AdditionalProperties: false, Properties: map[string]*huma.Schema{
			"ufwLockdown": {Type: "boolean"}, "fail2ban": {Type: "boolean"}, "realisticFallback": {Type: "boolean"},
			"sshAllowlist": {Type: "array", MaxItems: new(16), Items: &huma.Schema{Type: "string", Description: "IP address or CIDR range."}},
		}},
		"dns":          nodeDNSWriteSchema(),
		"coreRecipes":  nodeRecipesWriteSchema(create),
		"coreVersions": versions,
	}
	schema := &huma.Schema{Type: "object", Properties: fields}
	if create {
		schema.Required = []string{"name", "address"}
		multiplier.Default = 1
		fields["protocol"] = &huma.Schema{Type: "string", Enum: enum(nodeinput.Protocols)}
		fields["intendedEngines"] = &huma.Schema{Type: "array", MaxItems: new(7), UniqueItems: true, Items: &huma.Schema{Type: "string", Enum: enum(nodeinput.Engines)}}
		fields["singboxEngine"] = &huma.Schema{Type: "boolean"}
	} else {
		fields["policyId"] = &huma.Schema{Type: "string", Format: "uuid", Nullable: true}
	}
	return &huma.RequestBody{Required: true, Content: map[string]*huma.MediaType{"application/json": {Schema: schema}}}
}

func nodeDNSWriteSchema() *huma.Schema {
	list := func(size, length int) *huma.Schema {
		return &huma.Schema{Type: "array", MaxItems: &size, Items: &huma.Schema{Type: "string", MinLength: new(1), MaxLength: &length}}
	}
	server := &huma.Schema{Type: "object", Required: []string{"address"}, Properties: map[string]*huma.Schema{
		"address":      {Type: "string", MinLength: new(1), MaxLength: new(253)},
		"domains":      list(64, 253),
		"expectIps":    list(32, 64),
		"skipFallback": {Type: "boolean", Default: false},
	}}
	return &huma.Schema{Type: "object", Nullable: true, Required: []string{"servers"}, Properties: map[string]*huma.Schema{
		"servers":       {Type: "array", MinItems: new(1), MaxItems: new(16), Items: server},
		"queryStrategy": {Type: "string", Enum: []any{"UseIP", "UseIPv4", "UseIPv6"}},
		"disableCache":  {Type: "boolean"},
	}}
}

func dnsEditorBody() *huma.RequestBody {
	dns := nodeDNSWriteSchema()
	dns.AdditionalProperties = false
	server := dns.Properties["servers"].Items
	server.AdditionalProperties = false
	server.Properties["address"].Description = "Unique IP address or HTTPS resolver URL."
	server.Properties["expectIps"].Items.Description = "IP address or CIDR range."
	schema := &huma.Schema{Type: "object", Required: []string{"dns"}, AdditionalProperties: false, Properties: map[string]*huma.Schema{"dns": dns}}
	return &huma.RequestBody{Required: true, Content: map[string]*huma.MediaType{"application/json": {Schema: schema}}}
}

func nodeRecipesWriteSchema(create bool) *huma.Schema {
	var limit *int
	if create {
		limit = new(64)
	}
	version := &huma.Schema{Type: "string", Pattern: nodeinput.RecipeVersionPattern, MaxLength: limit}
	tag := &huma.Schema{Type: "string", Pattern: nodeinput.RecipeTagPattern, MaxLength: limit}
	commit := &huma.Schema{Type: "string", Pattern: nodeinput.RecipeCommitPattern}
	recipe := func(engine, required string, fields map[string]*huma.Schema) *huma.Schema {
		fields["engine"] = &huma.Schema{Type: "string", Enum: []any{engine}}
		return &huma.Schema{Type: "object", Nullable: !create, AdditionalProperties: false, Required: strings.Fields("engine " + required), Properties: fields}
	}
	awg := recipe("amneziawg", "moduleTag moduleCommit toolsTag toolsCommit", map[string]*huma.Schema{
		"moduleTag": tag, "toolsTag": tag, "moduleCommit": commit, "toolsCommit": commit,
	})
	if create {
		modern := &huma.Schema{Type: "string", Pattern: `^v3\.1\.`}
		legacy := map[string]*huma.Schema{}
		for field, pin := range nodeinput.LegacyRecipePins() {
			legacy[field] = &huma.Schema{Type: "string", Enum: []any{pin}}
		}
		awg.OneOf = []*huma.Schema{
			{Type: "object", Properties: map[string]*huma.Schema{"moduleTag": modern, "toolsTag": modern}},
			{Type: "object", Properties: legacy},
		}
	}
	return &huma.Schema{Type: "object", AdditionalProperties: false, Properties: map[string]*huma.Schema{
		"naive": recipe("naive", "caddy xcaddy forwardproxy", map[string]*huma.Schema{
			"caddy": version, "xcaddy": version, "forwardproxy": {Type: "string", Pattern: nodeinput.RecipeProxyPattern},
		}),
		"amneziawg":     awg,
		"tproxy-server": recipe("tproxy-server", "commit", map[string]*huma.Schema{"commit": commit}),
	}}
}
