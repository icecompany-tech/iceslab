package snapshot

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/render"
)

// Small values remain ordinary JSON. A large expanded preset is split across
// hashed records so a supported list never has to fit in one scanner line.
const configChunkSize = 256 << 10
const maxPresetWireSize = 128 << 20
const maxDomainsWireSize = 4 << 20

type configPartLine struct {
	Kind   string          `json:"kind"`
	Preset string          `json:"preset,omitempty"` // Empty identifies the panel's three domain lists.
	Value  json.RawMessage `json:"value,omitempty"`
	Part   int             `json:"part,omitempty"`
	Parts  int             `json:"parts,omitempty"`
	Data   []byte          `json:"data,omitempty"`
}

// This record can be skipped by older readers. Their behavior for the omitted
// preset rules stays the same.
type presetListFailureLine struct {
	Kind    string            `json:"kind"`
	Preset  string            `json:"preset"`
	Failure PresetListFailure `json:"failure"`
}

func (p presetListFailureLine) valid(full *FullSettings) bool {
	_, hasRules := full.OwnPresets[p.Preset]
	return p.Preset != "" && len(p.Preset) <= 64 && p.Failure.valid() && !hasRules
}

func readPresetListFailure(line []byte, full *FullSettings) error {
	var p presetListFailureLine
	invalid := fmt.Errorf("%w: invalid preset list failure record", ErrBroken)
	if json.Unmarshal(line, &p) != nil || !p.valid(full) {
		return invalid
	}
	if _, exists := full.OwnPresetListFailures[p.Preset]; exists {
		return invalid
	}
	if full.OwnPresetListFailures == nil {
		full.OwnPresetListFailures = make(map[string]PresetListFailure)
	}
	full.OwnPresetListFailures[p.Preset] = p.Failure
	return nil
}

func configWireLimit(id string) int {
	if id == "" {
		return maxDomainsWireSize
	}
	return maxPresetWireSize
}

func encodeConfigRecords(enc *json.Encoder, full *FullSettings) error {
	if err := writeConfigValue(enc, "", full.DomainLists); err != nil {
		return err
	}
	for _, id := range slices.Sorted(maps.Keys(full.OwnPresets)) {
		if id == "" || full.OwnPresets[id] == nil {
			return fmt.Errorf("%w: invalid own preset", ErrBroken)
		}
		if err := writeConfigValue(enc, id, full.OwnPresets[id]); err != nil {
			return err
		}
	}
	for _, id := range slices.Sorted(maps.Keys(full.OwnPresetListFailures)) {
		record := presetListFailureLine{"presetListFailure", id, full.OwnPresetListFailures[id]}
		if !record.valid(full) {
			return fmt.Errorf("%w: invalid preset list failure record", ErrBroken)
		}
		if err := enc.Encode(record); err != nil {
			return fmt.Errorf("encode preset list failure: %w", err)
		}
	}
	return nil
}

func writeConfigValue(enc *json.Encoder, id string, value any) error {
	data, err := json.Marshal(value)
	if err != nil {
		return fmt.Errorf("marshal configuration value %q: %w", id, err)
	}
	if len(data) > configWireLimit(id) {
		return fmt.Errorf("%w: configuration value too large", ErrBroken)
	}
	record := configPartLine{Kind: "fullConfigPart", Preset: id}
	if len(data) <= configChunkSize {
		record.Value = data
		if err := enc.Encode(record); err != nil {
			return fmt.Errorf("encode configuration value %q: %w", id, err)
		}
		return nil
	}
	record.Parts = (len(data) + configChunkSize - 1) / configChunkSize
	for len(data) > 0 {
		n := min(configChunkSize, len(data))
		record.Part++
		record.Data = data[:n]
		if err := enc.Encode(record); err != nil {
			return fmt.Errorf("encode configuration value %q part %d: %w", id, record.Part, err)
		}
		data = data[n:]
	}
	return nil
}

type configRecordReader struct {
	preset      string
	part, parts int
	data        []byte
	domains     bool
}

func (r *configRecordReader) read(line []byte, full *FullSettings) error {
	var p configPartLine
	invalid := func() error { return fmt.Errorf("%w: invalid full configuration record", ErrBroken) }
	if err := json.Unmarshal(line, &p); err != nil || len(p.Preset) > 64 {
		return invalid()
	}
	limit := configWireLimit(p.Preset)
	value := p.Value
	if r.parts != 0 || p.Parts != 0 {
		if p.Parts < 2 || p.Parts > (limit+configChunkSize-1)/configChunkSize || p.Part != r.part+1 || p.Part > p.Parts || len(p.Value) != 0 {
			return invalid()
		}
		if len(p.Data) == 0 || len(p.Data) > configChunkSize || (p.Part < p.Parts && len(p.Data) != configChunkSize) {
			return invalid()
		}
		if r.parts != 0 && (p.Preset != r.preset || p.Parts != r.parts) {
			return invalid()
		}
		if len(r.data)+len(p.Data) > limit {
			return invalid()
		}
		r.preset, r.parts, r.part = p.Preset, p.Parts, p.Part
		r.data = append(r.data, p.Data...)
		if r.part < r.parts {
			return nil
		}
		value = r.data
		r.preset, r.parts, r.part, r.data = "", 0, 0, nil
	} else if p.Part != 0 || len(p.Data) != 0 || len(value) == 0 || len(value) > configChunkSize {
		return invalid()
	}
	if p.Preset == "" {
		var domains *render.ConfigDomains
		if r.domains || json.Unmarshal(value, &domains) != nil || domains == nil {
			return invalid()
		}
		full.DomainLists = *domains
		r.domains = true
		return nil
	}
	if _, exists := full.OwnPresets[p.Preset]; exists {
		return invalid()
	}
	if _, failed := full.OwnPresetListFailures[p.Preset]; failed {
		return invalid()
	}
	var rules []render.DeviceRouteRule
	if json.Unmarshal(value, &rules) != nil || rules == nil {
		return invalid()
	}
	if full.OwnPresets == nil {
		full.OwnPresets = make(map[string][]render.DeviceRouteRule)
	}
	full.OwnPresets[p.Preset] = rules
	return nil
}
