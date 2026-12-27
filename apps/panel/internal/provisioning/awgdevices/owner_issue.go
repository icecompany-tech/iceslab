package awgdevices

import (
	"context"
	"encoding/json"
	"strings"
	"time"

	"github.com/google/uuid"
	wire "github.com/icecompany-tech/iceslab/packages/contract"
)

// OwnerIssue is an assertion from the authenticated owner service for a single
// existing reservation. Neither a subscription link nor a device ID proves it.
type OwnerIssue struct {
	Identity
	OperationID  uuid.UUID
	IssuedAt     int64 // Unix seconds
	TelegramID   int64
	OwnerVersion int64
	// ExpectedRevision is the device revision for issue. Zero preserves legacy callers.
	ExpectedRevision int64
	PublicKey        string
	PSKSHA256        string
	Generation3      bool
}

func (o OwnerIssue) fresh() bool {
	now := time.Now().Unix()
	return o.IssuedAt <= now && o.IssuedAt > now-60
}

func (o OwnerIssue) validAssertion() bool {
	return o.OperationID != uuid.Nil && o.TelegramID > 0 && o.OwnerVersion > 0 && validPublicKey(o.PublicKey) && (o.PSKSHA256 == "" || wire.ValidAWGPSKDigest(o.PSKSHA256)) && o.fresh()
}

// ClientParameters contains device-specific configuration. In 3.1 this
// includes the node's shared client geometry. Keep it out of logs and caches.
// The panel sees only the public half of the device key pair.
type ClientParameters struct {
	PSKSHA256 string `json:"pskSha256,omitempty"`
	// DeliveryRevision advances with the node acknowledgement for this
	// binding. Revision remains the device CAS used by owner revocation.
	BindingID        uuid.UUID       `json:"bindingId"`
	DeliveryRevision int64           `json:"deliveryRevision"`
	Geometry3        json.RawMessage `json:"geometry3,omitempty"`
	Revision         int64           `json:"revision"`
	DeviceID         uuid.UUID       `json:"deviceId"`
	PublicKey        string          `json:"publicKey"`
	IP               string          `json:"ip"`
	Port             int32           `json:"port"`
	ServerPublicKey  string          `json:"serverPublicKey"`
	Obfuscation      json.RawMessage `json:"obfuscation"`
}

// bindingDigest already checked the complete allowlist, types, gateway,
// generation and effective node settings for this exact state.
func (d deliveryState) clientParameters() (ClientParameters, error) {
	var fields struct {
		ServerPublicKey string
		Obfuscation     map[string]json.RawMessage
	}
	if d.digest == "" || json.Unmarshal(d.binding.Config, &fields) != nil {
		return ClientParameters{}, ErrInvalid
	}
	if d.geometry != nil {
		return ClientParameters{Revision: d.selected.Revision, DeviceID: d.selected.DeviceID, PublicKey: d.selected.PublicKey, IP: d.selected.PeerIP.String(), Port: d.binding.Port, ServerPublicKey: fields.ServerPublicKey, Obfuscation: json.RawMessage("{}"), Geometry3: d.geometry.Client}, nil
	}
	// Reserve ample room for WGConf framing, the fixed keys, an IPv4
	// endpoint and the eleven uint32 directives in a medium-correction QR.
	remaining := 1024
	for k, raw := range fields.Obfuscation {
		if strings.HasPrefix(k, "i") {
			var v string
			if json.Unmarshal(raw, &v) != nil || len(v) > remaining || len(v) > 512 || strings.ContainsAny(v, "\x00\r\n") {
				return ClientParameters{}, ErrInvalid
			}
			remaining -= len(v)
		}
	}
	data, err := json.Marshal(fields.Obfuscation)
	if err != nil || len(data) > 32<<10 {
		return ClientParameters{}, ErrInvalid
	}
	return ClientParameters{Revision: d.selected.Revision, DeviceID: d.selected.DeviceID, PublicKey: d.selected.PublicKey, IP: d.selected.PeerIP.String(), Port: d.binding.Port, ServerPublicKey: fields.ServerPublicKey, Obfuscation: data}, nil
}

// IssueForOwner consumes the operation before the agent call and holds the
// owner mapping through the final receipt transaction. Never replay a response.
func (s *Store) IssueForOwner(ctx context.Context, agent Agent, target Target, o OwnerIssue) (ClientParameters, error) {
	if o.ExpectedRevision < 0 || !o.validAssertion() {
		return ClientParameters{}, ErrInvalid
	}
	ctx, cancel := context.WithDeadline(ctx, time.Unix(o.IssuedAt+60, 0))
	defer cancel()
	state, err := s.confirm(ctx, agent, target, o.Identity, &o)
	if err != nil {
		return ClientParameters{}, err
	}
	return state.parameters, nil
}
