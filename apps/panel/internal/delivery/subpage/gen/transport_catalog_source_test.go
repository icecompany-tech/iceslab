package gen

import (
	"path/filepath"
	"testing"
)

func TestReadTransportCatalogValidatesEveryFormatAndDoor(t *testing.T) {
	root := repoRoot(t)
	source, err := ReadTransportCatalog(filepath.Join(root, "packages", "shared", "src", "transport-catalog.json"))
	if err != nil {
		t.Fatal(err)
	}
	if len(source.FormatDoors) < 10 {
		t.Fatalf("format count = %d, want the complete table", len(source.FormatDoors))
	}
	projected := ProjectFormatDoors(source)
	if len(projected) != len(source.FormatDoors) {
		t.Fatal("projection dropped a format")
	}
	for format, cells := range projected {
		if len(cells) != len(source.Doors) {
			t.Fatalf("%s has %d cells, want %d", format, len(cells), len(source.Doors))
		}
	}
}

func TestValidateTransportCatalogRejectsDrift(t *testing.T) {
	base := TransportCatalogSource{
		ProtocolNames:    []string{"xray"},
		Doors:            []string{"vless"},
		XraySubprotocols: []string{"vless"},
		FormatDoors: map[string]map[string]FormatDoor{
			"plain": {"vless": {Carried: true}},
			"raw":   {"vless": {Carried: true}},
		},
	}
	cases := []struct {
		name   string
		mutate func(*TransportCatalogSource)
	}{
		{name: "duplicate door", mutate: func(s *TransportCatalogSource) { s.Doors = append(s.Doors, "vless") }},
		{name: "missing cell", mutate: func(s *TransportCatalogSource) { s.FormatDoors["plain"] = map[string]FormatDoor{} }},
		{name: "unknown door", mutate: func(s *TransportCatalogSource) { s.FormatDoors["plain"]["http"] = FormatDoor{Carried: true} }},
		{name: "invalid reason", mutate: func(s *TransportCatalogSource) { s.FormatDoors["plain"]["vless"] = FormatDoor{Why: "changed"} }},
		{name: "raw/plain drift", mutate: func(s *TransportCatalogSource) {
			s.FormatDoors["raw"]["vless"] = FormatDoor{Carried: false, Why: "no-uri-standard"}
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			copySource := TransportCatalogSource{
				ProtocolNames: append([]string(nil), base.ProtocolNames...), Doors: append([]string(nil), base.Doors...), XraySubprotocols: append([]string(nil), base.XraySubprotocols...),
				FormatDoors: map[string]map[string]FormatDoor{
					"plain": {"vless": base.FormatDoors["plain"]["vless"]},
					"raw":   {"vless": base.FormatDoors["raw"]["vless"]},
				},
			}
			tc.mutate(&copySource)
			if err := ValidateTransportCatalog(copySource); err == nil {
				t.Fatal("expected catalog drift to be rejected")
			}
		})
	}
}
