package contract

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
)

// EntryDrawing replaces the membership-dependent routing of an already prepared
// Xray entry. The rest of the live cascade must match BaseDigest.
type EntryDrawing struct {
	Mode         string          `json:"mode"`
	BaseDigest   string          `json:"baseDigest"`
	RoutingRules json.RawMessage `json:"routingRules"`
	Policy       json.RawMessage `json:"policy"`
}

// EntryBaseDigest binds the rules to the actual outbounds and handover process.
// The node implements the same projection in its independently built module.
func EntryBaseDigest(mode string, fragments json.RawMessage, chain *NodeChain) (string, error) {
	var base map[string]any
	if err := decodeDrawingJSON(fragments, &base); err != nil || base == nil {
		return "", errors.New("invalid entry fragments")
	}
	delete(base, "routingRules")
	var handover map[string]any
	switch {
	case mode == "legacy" && chain == nil:
	case mode == "handover" && chain != nil && chain.UserCore != nil:
		raw, err := json.Marshal(chain)
		if err != nil {
			return "", fmt.Errorf("marshal entry chain: %w", err)
		}
		if err := decodeDrawingJSON(raw, &handover); err != nil {
			return "", err
		}
		delete(handover, "userCore")
	default:
		return "", errors.New("invalid entry drawing mode or chain")
	}
	return digestDrawingJSON(map[string]any{"mode": mode, "fragments": base, "chain": handover})
}

// EntryDrawingDigest hashes the command as a JSON value, independent of the
// order in which either side wrote object keys. Rule order remains significant.
func EntryDrawingDigest(d EntryDrawing) (string, error) {
	if d.Mode != "legacy" && d.Mode != "handover" {
		return "", errors.New("invalid entry drawing mode")
	}
	base, err := hex.DecodeString(d.BaseDigest)
	if err != nil || len(base) != sha256.Size || hex.EncodeToString(base) != d.BaseDigest {
		return "", errors.New("invalid entry base digest")
	}
	var rules []map[string]any
	if err := decodeDrawingJSON(d.RoutingRules, &rules); err != nil || rules == nil {
		return "", errors.New("invalid entry routing rules")
	}
	for _, rule := range rules {
		if rule == nil {
			return "", errors.New("invalid null entry rule")
		}
	}
	var policy map[string]any
	if d.Policy != nil {
		if err := decodeDrawingJSON(d.Policy, &policy); err != nil {
			return "", err
		}
	}
	return digestDrawingJSON(map[string]any{"mode": d.Mode, "baseDigest": d.BaseDigest, "routingRules": rules, "policy": policy})
}

func decodeDrawingJSON(raw []byte, target any) error {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	if err := decoder.Decode(target); err != nil {
		return errors.New("invalid entry drawing JSON")
	}
	if err := decoder.Decode(new(json.RawMessage)); err != io.EOF {
		return errors.New("trailing entry drawing JSON")
	}
	return nil
}

func digestDrawingJSON(v any) (string, error) {
	raw, err := json.Marshal(v)
	if err != nil {
		return "", fmt.Errorf("marshal entry drawing: %w", err)
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:]), nil
}
