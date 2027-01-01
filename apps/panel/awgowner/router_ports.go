package awgowner

import (
	"bytes"
	"context"
	"encoding/json"
	"net/netip"
	"sync/atomic"
	"time"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/awgprofile"
)

const RouterPorts Action = "router-ports"

// PrepareRouterPorts binds a one-use confirmation to the installed delivery.
func (c *Client) PrepareRouterPorts(ctx context.Context, actor Account, d Device, deliveryRevision int64) (Prompt, error) {
	if deliveryRevision < 1 {
		return Prompt{}, ErrInvalid
	}
	return c.prepare(ctx, actor, RouterPorts, d, deliveryRevision)
}

type PortRange = awgprofile.RouterRange

// RouterParameters is a private mapping allowlist. Configure management
// separately on the trusted LAN. Discard on withdrawal or at ValidUntil.
type RouterParameters struct {
	ExternalIP     netip.Addr  `json:"-"`
	ValidUntil     time.Time   `json:"-"`
	TrustedLANOnly bool        `json:"-"`
	Ranges         []PortRange `json:"-"`
}

func (RouterParameters) String() string     { return "[private AWG router parameters]" }
func (p RouterParameters) GoString() string { return p.String() }

type portExport struct {
	reply awgprofile.PortReply
	used  atomic.Bool
}

func (c *Client) portResult(a *approval, raw []byte) (Result, error) {
	var p awgprofile.PortReply
	now := time.Now()
	if json.Unmarshal(raw, &p) != nil || !a.prompt.validAt(now) || !p.ValidAt(now) ||
		p.OperationID != a.operation || p.BindingID != c.cfg.BindingID || p.Generation != c.generation() ||
		p.DeviceID != a.device.ID || p.Revision != a.device.Revision || p.DeliveryRevision != a.prompt.DeliveryRevision {
		return Result{}, ErrResponse
	}
	canonical, err := json.Marshal(p)
	if err != nil || !bytes.Equal(raw, canonical) {
		return Result{}, ErrResponse
	}
	return Result{Action: RouterPorts, OperationID: p.OperationID, DeviceID: p.DeviceID, Revision: p.Revision, DeliveryRevision: p.DeliveryRevision, ports: &portExport{reply: p}}, nil
}

// MiniUPnP consumes an approved snapshot once, including across Result copies.
// It neither opens a listener nor configures a router.
func (r Result) MiniUPnP() (RouterParameters, error) {
	if r.ports == nil || r.Action != RouterPorts {
		return RouterParameters{}, ErrInvalid
	}
	p := r.ports.reply
	if p.OperationID != r.OperationID || p.DeviceID != r.DeviceID || p.Revision != r.Revision || p.DeliveryRevision != r.DeliveryRevision || !p.ValidAt(time.Now()) || !r.ports.used.CompareAndSwap(false, true) {
		return RouterParameters{}, ErrApproval
	}
	return RouterParameters{ExternalIP: p.ExternalIP, ValidUntil: time.Unix(p.ValidUntil, 0), TrustedLANOnly: true, Ranges: append([]PortRange(nil), p.Ranges...)}, nil
}
