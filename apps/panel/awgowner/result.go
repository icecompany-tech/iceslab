package awgowner

import (
	"encoding/json"

	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/render"
)

// Result is an acknowledgement of a reservation or issuance, or a queued
// withdrawal. The latter does not prove the node removed the device.
type Result struct {
	Action           Action
	OperationID      uuid.UUID
	DeviceID         uuid.UUID
	Revision         int64
	DeliveryRevision int64
	issued           *issuance
	ports            *portExport
}

type issuance struct {
	key, pskHash string
	generation3  bool
	version      render.AWGRouterVersion
	raw          []byte
}

func (Result) String() string     { return "[AWG result]" }
func (r Result) GoString() string { return r.String() }

func (c *Client) result(a *approval, raw []byte) (Result, error) {
	r := Result{Action: a.prompt.Action, OperationID: a.operation, DeviceID: a.device.ID}
	switch r.Action {
	case RouterPorts:
		return c.portResult(a, raw)
	case Reserve:
		rev, err := positiveField(raw, "revision")
		if err != nil {
			return Result{}, err
		}
		r.Revision = rev
	case Issue:
		delivery, err := parseIssue(raw, c.cfg, a.operation, a.device)
		if err != nil {
			return Result{}, err
		}
		r.Revision = a.device.Revision
		r.DeliveryRevision = delivery
		r.issued = &issuance{key: a.device.PublicKey, pskHash: a.device.PSKSHA256, generation3: c.cfg.Generation3,
			version: render.AWGRouterVersion{DeviceID: a.device.ID, BindingID: c.cfg.BindingID, Revision: delivery}, raw: raw}
	case Revoke:
		if len(raw) != 0 {
			return Result{}, ErrResponse
		}
	default:
		return Result{}, ErrInvalid
	}
	return r, nil
}

// Profile is local material for the owner's device. Neither output is a
// bot callback. Do not put either payload in logs or shared chat messages.
type Profile struct {
	Config  string `json:"-"`
	QR      []byte `json:"-"`
	Action  string
	version render.AWGRouterVersion
}

func (Profile) String() string     { return "[private AWG profile]" }
func (p Profile) GoString() string { return p.String() }

// Export is offline. Private keys and the optional PSK are never passed
// to the HTTP client. Pass the last installed profile for update guidance.
func (r Result) Export(privateKey, psk string, previous *Profile) (Profile, error) {
	i := r.issued
	if i == nil {
		return Profile{}, ErrInvalid
	}
	var params struct {
		Host, IP string
		Port     int
	}
	if json.Unmarshal(i.raw, &params) != nil {
		return Profile{}, ErrResponse
	}
	c := render.AWGClient{PrivateKey: privateKey, PresharedKey: psk, PSKSHA256: i.pskHash,
		Name: "AWG", Host: params.Host, Port: params.Port, IP: params.IP, Generation3: i.generation3,
		Profile: render.ParseAWGProfile(i.raw, i.generation3)}
	var old *render.AWGRouterProfile
	if previous != nil {
		old = &render.AWGRouterProfile{Version: previous.version, Config: previous.Config}
	}
	p, err := c.RouterProfile(i.key, i.version, old)
	if err != nil {
		return Profile{}, ErrInvalid
	}
	return Profile{Config: p.Config, QR: p.QR, Action: p.Action, version: p.Version}, nil
}
