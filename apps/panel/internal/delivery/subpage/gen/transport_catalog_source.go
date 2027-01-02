package gen

import (
	"encoding/json"
	"fmt"
	"os"
	"reflect"
)

type TransportCatalogSource struct {
	ProtocolNames    []string                         `json:"protocolNames"`
	Doors            []string                         `json:"doors"`
	XraySubprotocols []string                         `json:"xraySubprotocols"`
	FormatDoors      map[string]map[string]FormatDoor `json:"formatDoors"`
}

type FormatDoor struct {
	Carried       bool   `json:"carried"`
	ExceptReality bool   `json:"exceptReality,omitempty"`
	ExceptSs2022  bool   `json:"exceptSs2022,omitempty"`
	NotYet        string `json:"notYet,omitempty"`
	Why           string `json:"why,omitempty"`
}

func ReadTransportCatalog(path string) (TransportCatalogSource, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return TransportCatalogSource{}, fmt.Errorf("read transport catalog: %w", err)
	}
	var source TransportCatalogSource
	if err := json.Unmarshal(data, &source); err != nil {
		return TransportCatalogSource{}, fmt.Errorf("decode transport catalog: %w", err)
	}
	if err := ValidateTransportCatalog(source); err != nil {
		return TransportCatalogSource{}, err
	}
	return source, nil
}

func ValidateTransportCatalog(source TransportCatalogSource) error {
	if len(source.ProtocolNames) == 0 || len(source.Doors) == 0 || len(source.XraySubprotocols) == 0 || len(source.FormatDoors) == 0 {
		return fmt.Errorf("transport catalog is incomplete")
	}
	if err := uniqueNames("protocol", source.ProtocolNames); err != nil {
		return err
	}
	if err := uniqueNames("door", source.Doors); err != nil {
		return err
	}
	if err := uniqueNames("xray subprotocol", source.XraySubprotocols); err != nil {
		return err
	}
	doorSet := make(map[string]struct{}, len(source.Doors))
	for _, door := range source.Doors {
		doorSet[door] = struct{}{}
	}
	for format, cells := range source.FormatDoors {
		if len(cells) != len(source.Doors) {
			return fmt.Errorf("format %q has %d door cells, want %d", format, len(cells), len(source.Doors))
		}
		for door, cell := range cells {
			if _, ok := doorSet[door]; !ok {
				return fmt.Errorf("format %q has unknown door %q", format, door)
			}
			if cell.Carried {
				if cell.Why != "" {
					return fmt.Errorf("carried %s/%s has gap reason", format, door)
				}
				continue
			}
			switch cell.Why {
			case "client-lacks-protocol", "client-lacks-cipher", "no-uri-standard", "not-yet":
			default:
				return fmt.Errorf("uncarried %s/%s has invalid reason %q", format, door, cell.Why)
			}
			if cell.ExceptReality || cell.ExceptSs2022 || cell.NotYet != "" {
				return fmt.Errorf("uncarried %s/%s has carried-only metadata", format, door)
			}
		}
	}
	plain, hasPlain := source.FormatDoors["plain"]
	raw, hasRaw := source.FormatDoors["raw"]
	if !hasPlain || !hasRaw {
		return fmt.Errorf("transport catalog must define both plain and raw format doors")
	}
	if !reflect.DeepEqual(raw, plain) {
		return fmt.Errorf("transport catalog raw/plain format doors drifted")
	}
	return nil
}

func ProjectFormatDoors(source TransportCatalogSource) map[string]map[string]FormatDoor {
	projected := make(map[string]map[string]FormatDoor, len(source.FormatDoors))
	for format, cells := range source.FormatDoors {
		copyCells := make(map[string]FormatDoor, len(cells))
		for door, cell := range cells {
			copyCells[door] = cell
		}
		projected[format] = copyCells
	}
	return projected
}

func uniqueNames(kind string, values []string) error {
	seen := make(map[string]struct{}, len(values))
	for _, value := range values {
		if value == "" {
			return fmt.Errorf("%s name is empty", kind)
		}
		if _, ok := seen[value]; ok {
			return fmt.Errorf("duplicate %s %q", kind, value)
		}
		seen[value] = struct{}{}
	}
	return nil
}
