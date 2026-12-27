package contract

import (
	"context"
	"io"
	"time"

	"github.com/google/uuid"
	wire "github.com/icecompany-tech/iceslab/packages/contract"
)

// ReadInventory obtains one complete native-GRE inventory over the registered
// mTLS transport. The wire decoder owns the closed-schema and semantic checks;
// this method only accepts a bounded, successful response and never returns a
// partially decoded value.
func (t NativeGRETransport) ReadInventory(ctx context.Context, nodeID uuid.UUID) (wire.NativeGREInventory, error) {
	if t.Agents == nil {
		return wire.NativeGREInventory{}, ErrAgentUnavailable
	}
	response, err := t.Agents.requestAgent(ctx, nodeID, "GET", wire.NativeGREInventoryPath, nil)
	if err != nil {
		return wire.NativeGREInventory{}, err
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode == 404 {
		return wire.NativeGREInventory{}, ErrAgentUnsupported
	}
	if response.StatusCode != 200 {
		return wire.NativeGREInventory{}, ErrAgentUnconfirmed
	}
	if response.ContentLength > wire.NativeGREInventoryMaxBytes {
		return wire.NativeGREInventory{}, ErrAgentUnconfirmed
	}
	body, err := io.ReadAll(io.LimitReader(response.Body, wire.NativeGREInventoryMaxBytes+1))
	if err != nil || int64(len(body)) > wire.NativeGREInventoryMaxBytes {
		return wire.NativeGREInventory{}, ErrAgentUnconfirmed
	}
	if response.TLS == nil || len(response.TLS.VerifiedChains) == 0 {
		return wire.NativeGREInventory{}, ErrAgentUnconfirmed
	}
	inventory, err := wire.DecodeNativeGREInventory(body, nodeID, time.Now().UTC())
	if err != nil {
		return wire.NativeGREInventory{}, ErrAgentUnconfirmed
	}
	return inventory, nil
}
