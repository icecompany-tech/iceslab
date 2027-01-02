package awgowner

import (
	"context"
	"crypto/rand"
	"errors"
	"net/http"
	"sync"
	"time"

	"github.com/google/uuid"
	wire "github.com/icecompany-tech/iceslab/packages/contract"
)

// Prompt describes what the bot must show before asking for a button press.
// Only CallbackData belongs in the button. No ID is parsed from a callback.
type Prompt struct {
	Action           Action
	DeliveryRevision int64
	DeviceID         uuid.UUID
	OperationID      uuid.UUID
	BindingID        uuid.UUID
	Generation       int
	ExpiresAt        time.Time
	token            string
}

// The panel accepts an assertion for exactly 60 Unix seconds. Keep the
// local monotonic deadline too: a backward wall step cannot extend a click.
func (p Prompt) issuedAt() int64 { return p.ExpiresAt.Unix() - 60 }

func (p Prompt) validAt(now time.Time) bool {
	return now.Before(p.ExpiresAt) && now.Unix() >= p.issuedAt() && now.Unix() < p.ExpiresAt.Unix()
}

func (p Prompt) CallbackData() string { return p.token }
func (Prompt) String() string         { return "[AWG approval]" }
func (p Prompt) GoString() string     { return p.String() }

type approval struct {
	prompt    Prompt
	actor     Account
	device    Device
	version   int64
	operation uuid.UUID
}

const approvalLimit = 1024

type approvals struct {
	mu      sync.Mutex
	closed  bool
	buttons map[string]*approval
	devices map[uuid.UUID]*approval
}

// Client maintains one-use approvals for a single bot process and listener.
// A restart invalidates pending prompts. Multiple handlers may share a client.
type Client struct {
	cfg     Config
	http    *http.Client
	pending *approvals
}

func New(cfg Config) (*Client, error) {
	if cfg.BindingID == uuid.Nil {
		return nil, ErrInvalid
	}
	link, err := newTransport(cfg)
	if err != nil {
		return nil, err
	}
	return &Client{cfg: cfg, http: link, pending: &approvals{
		buttons: make(map[string]*approval), devices: make(map[uuid.UUID]*approval),
	}}, nil
}

// Close discards unconfirmed buttons. It does not undo in-flight writes.
func (c *Client) Close() {
	if c == nil || c.pending == nil {
		return
	}
	q := c.pending
	q.mu.Lock()
	q.closed = true
	clear(q.buttons)
	clear(q.devices)
	q.mu.Unlock()
	c.http.CloseIdleConnections()
}

func validIntent(actor Account, action Action, d Device) bool {
	if actor.OwnerID == uuid.Nil || actor.TelegramID <= 0 || d.ID == uuid.Nil ||
		(action != Reserve && action != Issue && action != Revoke && action != RouterPorts) ||
		(action == Reserve && d.Revision != 0) || (action != Reserve && d.Revision <= 0) ||
		len(d.PublicKey) != 44 || (d.PSKSHA256 != "" && !wire.ValidAWGPSKDigest(d.PSKSHA256)) {
		return false
	}
	return validAWGKey(d.PublicKey)
}

func (c *Client) generation() int {
	if c.cfg.Generation3 {
		return 3
	}
	return 1
}

func (c *Client) pair(actor Account) map[string]any {
	return map[string]any{"ownerId": actor.OwnerID, "telegramId": actor.TelegramID,
		"bindingId": c.cfg.BindingID, "generation": c.generation()}
}

func (c *Client) version(ctx context.Context, actor Account) (int64, error) {
	raw, err := post(ctx, c.http, c.cfg.Address, "owner-version", c.pair(actor))
	if err != nil {
		return 0, err
	}
	return positiveField(raw, "ownerVersion")
}

// Prepare performs a read only. Keep device IDs stable across retries. A
// reservation, issuance and revocation each need their own explicit approval.
func (c *Client) Prepare(ctx context.Context, actor Account, action Action, d Device) (Prompt, error) {
	return c.prepare(ctx, actor, action, d, 0)
}

func (c *Client) prepare(ctx context.Context, actor Account, action Action, d Device, delivery int64) (Prompt, error) {
	if c == nil || c.pending == nil || !validIntent(actor, action, d) || (action == RouterPorts) != (delivery > 0) {
		return Prompt{}, ErrInvalid
	}
	q := c.pending
	q.mu.Lock()
	if q.closed {
		q.mu.Unlock()
		return Prompt{}, ErrApproval
	}
	now := time.Now()
	for token, a := range q.buttons {
		if !a.prompt.validAt(now) {
			delete(q.buttons, token)
			delete(q.devices, a.device.ID)
		}
	}
	if q.devices[d.ID] != nil || len(q.devices) >= approvalLimit {
		q.mu.Unlock()
		return Prompt{}, ErrBusy
	}
	a := &approval{actor: actor, device: d}
	q.devices[d.ID] = a
	q.mu.Unlock()
	version, err := c.version(ctx, actor)
	q.mu.Lock()
	defer q.mu.Unlock()
	if err != nil || q.closed || ctx.Err() != nil {
		delete(q.devices, d.ID)
		if err != nil {
			return Prompt{}, err
		}
		return Prompt{}, ErrApproval
	}
	token := "awg1." + rand.Text()
	if q.buttons[token] != nil {
		delete(q.devices, d.ID)
		return Prompt{}, ErrBusy
	}
	a.prompt = Prompt{Action: action, DeliveryRevision: delivery, DeviceID: d.ID, BindingID: c.cfg.BindingID, Generation: c.generation(),
		ExpiresAt: time.Now().Add(time.Minute), token: token}
	a.version = version
	a.operation = uuid.New()
	a.prompt.OperationID = a.operation
	q.buttons[token] = a
	return a.prompt, nil
}

// take atomically consumes this actor's button before any network writes.
// A foreign caller cannot burn the legitimate owner's approval.
func (c *Client) take(actor Account, token string) *approval {
	if c == nil || c.pending == nil || len(token) > 64 {
		return nil
	}
	q := c.pending
	q.mu.Lock()
	defer q.mu.Unlock()
	a := q.buttons[token]
	if a == nil || a.actor != actor || q.closed {
		return nil
	}
	delete(q.buttons, token)
	if !a.prompt.validAt(time.Now()) {
		delete(q.devices, a.device.ID)
		return nil
	}
	return a
}

func (c *Client) release(a *approval) {
	c.pending.mu.Lock()
	defer c.pending.mu.Unlock()
	delete(c.pending.devices, a.device.ID)
}

func (c *Client) Cancel(actor Account, token string) error {
	a := c.take(actor, token)
	if a == nil {
		return ErrApproval
	}
	c.release(a)
	return nil
}

// Confirm uses only the immutable selection made before the click. Even
// an ambiguous timeout consumes the button. Never retry a mutation here.
func (c *Client) Confirm(ctx context.Context, actor Account, token string) (Result, error) {
	a := c.take(actor, token)
	if a == nil {
		return Result{}, ErrApproval
	}
	defer c.release(a)
	ctx, cancel := context.WithDeadline(ctx, a.prompt.ExpiresAt)
	defer cancel()
	version, err := c.version(ctx, actor)
	if err != nil {
		return Result{}, err
	}
	if version != a.version {
		return Result{}, ErrConflict
	}
	if ctx.Err() != nil || !a.prompt.validAt(time.Now()) {
		return Result{}, ErrApproval
	}
	body := c.pair(actor)
	body["ownerVersion"] = a.version
	body["operationId"] = a.operation
	body["issuedAt"] = a.prompt.issuedAt()
	body["deviceId"] = a.device.ID
	body["publicKey"] = a.device.PublicKey
	if a.device.PSKSHA256 != "" {
		body["pskSha256"] = a.device.PSKSHA256
	}
	if a.prompt.Action == RouterPorts {
		body["deliveryRevision"] = a.prompt.DeliveryRevision
	}
	if a.prompt.Action != Reserve {
		body["expectedRevision"] = a.device.Revision
	}
	raw, err := post(ctx, c.http, c.cfg.Address, string(a.prompt.Action), body)
	if err != nil {
		return Result{}, errors.Join(ErrOutcomeUnknown, err)
	}
	result, err := c.result(a, raw)
	if err != nil {
		return Result{}, errors.Join(ErrOutcomeUnknown, err)
	}
	// A write may have reached the panel. Never return late credentials
	// or retry the action after the confirmation window closes.
	if ctx.Err() != nil || !a.prompt.validAt(time.Now()) {
		return Result{}, errors.Join(ErrOutcomeUnknown, ErrResponse)
	}
	return result, nil
}
