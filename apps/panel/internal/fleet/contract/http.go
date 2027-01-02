package contract

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	wire "github.com/icecompany-tech/iceslab/packages/contract"
	"github.com/jackc/pgx/v5"
)

const (
	userAgentTimeout = 10 * time.Second
	maxUserAckBytes  = 8 << 10
)

var (
	ErrAgentUnavailable           = errors.New("node or panel-client identity unavailable")
	ErrAgentUnsupported           = errors.New("node does not support the user operation")
	ErrAgentAWGUnsupported        = fmt.Errorf("%w: node has no AWG membership endpoint", ErrAgentUnsupported)
	ErrAgentLegacyReceipt         = errors.New("node acknowledged membership without confirming the AWG check")
	ErrAgentUnconfirmed           = errors.New("node did not confirm the user operation")
	ErrAgentAWGCheckUnavailable   = fmt.Errorf("%w: node cannot verify WireGuard state", ErrAgentUnconfirmed)
	ErrAgentEntryStateConflict    = fmt.Errorf("%w: entry drawing state conflict", ErrAgentUnconfirmed)
	ErrAgentAWGDevicesUnsupported = fmt.Errorf("%w: node has no AWG devices endpoint", ErrAgentUnsupported)
	ErrAgentAWGDevicesStale       = fmt.Errorf("%w: AWG device snapshot is stale", ErrAgentUnconfirmed)
	errInvalidUserCommand         = errors.New("invalid node user command")
)

// UserTransport sends worker commands to the agent using Fleet's registered address.
// Acknowledgements match the exact user and revision that the worker requested.
type UserTransport struct {
	nodes    *Nodes
	mu       sync.Mutex
	material panelClientMaterial
	client   *http.Client
	pinned   *inboundAgentTarget
}

type RotateCertificateResponse struct {
	OK          bool   `json:"ok"`
	Fingerprint string `json:"fingerprint"`
	ConfirmBy   string `json:"confirmBy"`
}

// PresentedCertificate returns the leaf observed on a live mTLS connection.
// The certificate is returned in memory only; callers must not persist it.
func (t *UserTransport) PresentedCertificate(ctx context.Context, nodeID uuid.UUID) (*x509.Certificate, error) {
	res, err := t.requestAgent(ctx, nodeID, http.MethodGet, "/healthz", nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode != http.StatusOK || res.TLS == nil || len(res.TLS.PeerCertificates) == 0 {
		return nil, ErrAgentUnconfirmed
	}
	leaf := res.TLS.PeerCertificates[0]
	copyLeaf := *leaf
	return &copyLeaf, nil
}

// RotateCertificate asks an agent to stage a new server certificate. The
// caller must confirm it over a fresh mTLS connection before ConfirmBy.
func (t *UserTransport) RotateCertificate(ctx context.Context, nodeID uuid.UUID, certPEM, keyPEM string) (RotateCertificateResponse, error) {
	if certPEM == "" || keyPEM == "" {
		return RotateCertificateResponse{}, errInvalidUserCommand
	}
	res, err := t.requestAgent(ctx, nodeID, http.MethodPost, "/rotateCert", struct {
		CertPEM string `json:"certPem"`
		KeyPEM  string `json:"keyPem"`
	}{certPEM, keyPEM})
	if err != nil {
		return RotateCertificateResponse{}, err
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode == http.StatusNotFound {
		return RotateCertificateResponse{}, ErrAgentUnsupported
	}
	if res.StatusCode != http.StatusOK {
		return RotateCertificateResponse{}, ErrAgentUnconfirmed
	}
	var out RotateCertificateResponse
	if json.NewDecoder(io.LimitReader(res.Body, 16<<10)).Decode(&out) != nil || !out.OK || len(out.Fingerprint) != 64 || strings.Trim(out.Fingerprint, "0123456789abcdef") != "" || out.ConfirmBy == "" {
		return RotateCertificateResponse{}, ErrAgentUnconfirmed
	}
	if _, err := time.Parse(time.RFC3339, out.ConfirmBy); err != nil {
		return RotateCertificateResponse{}, ErrAgentUnconfirmed
	}
	return out, nil
}

func (t *UserTransport) ConfirmCertificate(ctx context.Context, nodeID uuid.UUID, fingerprint string) error {
	if len(fingerprint) != 64 || strings.Trim(fingerprint, "0123456789abcdef") != "" {
		return errInvalidUserCommand
	}
	res, err := t.requestAgent(ctx, nodeID, http.MethodPost, "/rotateCert/confirm", struct {
		Fingerprint string `json:"fingerprint"`
	}{fingerprint})
	if err != nil {
		return err
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode == http.StatusNotFound {
		return ErrAgentUnsupported
	}
	if res.StatusCode != http.StatusOK {
		return ErrAgentUnconfirmed
	}
	return nil
}

type panelClientMaterial struct{ ca, cert, key string }

type inboundAgentTarget struct {
	node     uuid.UUID
	host     string
	material panelClientMaterial
}

// NewInboundTransport pins all HTTP legs to the address in the render snapshot.
func NewInboundTransport(ctx context.Context, nodes *Nodes, node uuid.UUID, address string) (*UserTransport, error) {
	ctx, cancel := context.WithTimeout(ctx, userAgentTimeout)
	defer cancel()
	target, err := nodes.transportTarget(ctx, node, &address)
	if err != nil {
		return nil, err
	}
	return &UserTransport{nodes: nodes, pinned: target}, nil
}

func NewUserTransport(nodes *Nodes) *UserTransport { return &UserTransport{nodes: nodes} }

// AddUser grants the exact, nonempty scope. Revocations use RemoveUser explicitly.
func (t *UserTransport) AddUser(ctx context.Context, nodeID uuid.UUID, user wire.AddUserRequest, revision int64) error {
	command, err := userCommand(user.UserID, revision, &user)
	if err != nil {
		return err
	}
	return t.reconcile(ctx, nodeID, command)
}

func (t *UserTransport) RemoveUser(ctx context.Context, nodeID uuid.UUID, userID string, revision int64) error {
	command, err := userCommand(userID, revision, nil)
	if err != nil {
		return err
	}
	return t.reconcile(ctx, nodeID, command)
}

type reconcileUserCommand struct {
	UserID   string               `json:"userId"`
	Revision int64                `json:"revision"`
	Add      *wire.AddUserRequest `json:"add,omitempty"`
}

func userCommand(rawID string, revision int64, add *wire.AddUserRequest) (reconcileUserCommand, error) {
	id, err := uuid.Parse(rawID)
	if len(rawID) != 36 || err != nil || revision <= 0 {
		return reconcileUserCommand{}, errInvalidUserCommand
	}
	cmd := reconcileUserCommand{id.String(), revision, add}
	if add == nil {
		return cmd, nil
	}
	if add.InboundIDs == nil || len(*add.InboundIDs) == 0 {
		return reconcileUserCommand{}, errInvalidUserCommand
	}
	for _, inbound := range *add.InboundIDs {
		if strings.TrimSpace(inbound) == "" || strings.Contains(inbound, ",") {
			return reconcileUserCommand{}, errInvalidUserCommand
		}
	}
	add.UserID = cmd.UserID
	return cmd, nil
}

func (t *UserTransport) reconcile(ctx context.Context, nodeID uuid.UUID, cmd reconcileUserCommand) error {
	return t.sendMembership(ctx, nodeID, "/reconcileUser", cmd, cmd, "")
}

// EntryState returns the agent's CAS token for its current entry drawing.
func (t *UserTransport) EntryState(ctx context.Context, nodeID uuid.UUID) (string, error) {
	b, err := t.exchange(ctx, nodeID, http.MethodGet, "/entryDrawingState", nil)
	if err != nil {
		return "", err
	}
	fields, ok := agentFields(b.body, true, "mode", "stateDigest")
	mode, digest := agentString(fields["mode"]), agentString(fields["stateDigest"])
	if !ok || (mode != "legacy" && mode != "handover") || !validEntryDigest(digest) {
		return "", ErrAgentUnconfirmed
	}
	return digest, nil
}

// EntryRosterEpoch identifies one agent process and its current ownership
// of the entry. It stays stable as individual subscribers are reconciled.
func (t *UserTransport) EntryRosterEpoch(ctx context.Context, nodeID uuid.UUID) (string, bool, error) {
	reply, err := t.exchange(ctx, nodeID, http.MethodGet, "/entryRosterEpoch", nil)
	if err != nil {
		return "", false, err
	}
	fields, ok := agentFields(reply.body, true, "epoch", "owned")
	epoch := agentString(fields["epoch"])
	if !ok || !validEntryDigest(epoch) {
		return "", false, ErrAgentUnconfirmed
	}
	switch string(fields["owned"]) {
	case "true":
		return epoch, true, nil
	case "false":
		return epoch, false, nil
	default:
		return "", false, ErrAgentUnconfirmed
	}
}

type reconcileEntryCommand struct {
	reconcileUserCommand
	ExpectedState       string            `json:"expectedState"`
	Drawing             wire.EntryDrawing `json:"drawing"`
	DrawingDigest       string            `json:"drawingDigest"`
	RequiredRosterEpoch string            `json:"requiredRosterEpoch,omitempty"`
}

// AddEntryUser applies a drawing and grant together, conditional on the state previously read.
func (t *UserTransport) AddEntryUser(ctx context.Context, nodeID uuid.UUID, user wire.AddUserRequest, revision int64, expectedState string, drawing wire.EntryDrawing, digest string) error {
	return t.sendEntryUser(ctx, nodeID, user, revision, expectedState, drawing, digest, "")
}

// RestoreEntryUser only repairs a roster for the same agent process and
// ownership generation that triggered recovery. The agent checks this under
// its push lock before changing either the drawing or the user's fence.
func (t *UserTransport) RestoreEntryUser(ctx context.Context, nodeID uuid.UUID, user wire.AddUserRequest, revision int64, expectedState string, drawing wire.EntryDrawing, digest, epoch string) error {
	if !validEntryDigest(epoch) {
		return errInvalidUserCommand
	}
	return t.sendEntryUser(ctx, nodeID, user, revision, expectedState, drawing, digest, epoch)
}

func (t *UserTransport) sendEntryUser(ctx context.Context, nodeID uuid.UUID, user wire.AddUserRequest, revision int64, expectedState string, drawing wire.EntryDrawing, digest, epoch string) error {
	command, err := userCommand(user.UserID, revision, &user)
	if err != nil {
		return err
	}
	if !validEntryDigest(expectedState) || !validEntryDigest(digest) {
		return errInvalidUserCommand
	}
	actual, err := wire.EntryDrawingDigest(drawing)
	if err != nil || actual != digest {
		return errInvalidUserCommand
	}
	entry := reconcileEntryCommand{reconcileUserCommand: command, ExpectedState: expectedState, Drawing: drawing, DrawingDigest: digest, RequiredRosterEpoch: epoch}
	path, err := scopedPolicyPath("/reconcileEntryUser", drawing.Policy, true, drawing.Mode == "handover")
	if err != nil {
		return err
	}
	if drawing.Mode == "handover" && grantsChainProfile(drawing) {
		parent, ok := ctx.Value(profileLifetimeKey{}).(context.Context)
		if !ok {
			parent = ctx
		}
		return t.watchEntry(ctx, parent, nodeID, command, entry, digest)
	}
	return t.sendMembership(ctx, nodeID, path, command, entry, digest)
}

// Positive AWG grants must reach an endpoint that an older node cannot apply.
// Other operations retain their old routes, but an older receipt cannot confirm
// that a revoked or omitted AWG peer was actually removed.
func (t *UserTransport) sendMembership(ctx context.Context, nodeID uuid.UUID, path string, cmd reconcileUserCommand, payload any, digest string) error {
	if cmd.Add != nil && (cmd.Add.Credentials.AmneziaWGAllowedIP != "" || cmd.Add.Credentials.AmneziaWGAllowedIP3 != "") {
		path = "/v2" + path
	}
	reply, err := t.exchange(ctx, nodeID, http.MethodPost, path, payload)
	if err != nil {
		return err
	}
	if !userAcknowledged(reply.body, cmd, digest) {
		return ErrAgentUnconfirmed
	}
	if !reply.awgChecked {
		return ErrAgentLegacyReceipt
	}
	return nil
}

func validEntryDigest(s string) bool {
	return len(s) == 64 && strings.Trim(s, "0123456789abcdef") == ""
}

// agentAddress follows nodes.schemas.ts AddressSchema: IPv4 or DNS, optionally
// followed by a decimal port. The hostname used in TLS comes from this address.
func agentAddress(address string) (string, error) {
	if len(address) < 3 || len(address) > 255 {
		return "", ErrAgentUnavailable
	}
	host, port, found := strings.Cut(address, ":")
	if host == "" || strings.Trim(host, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789.-") != "" {
		return "", ErrAgentUnavailable
	}
	if !found {
		port = "1337"
	} else {
		n, err := strconv.ParseUint(port, 10, 16)
		if err != nil || len(port) > 5 || n == 0 {
			return "", ErrAgentUnavailable
		}
		port = strconv.FormatUint(n, 10)
	}
	return net.JoinHostPort(host, port), nil
}

type agentReply struct {
	body       []byte
	awgChecked bool
}

// exchange applies one deadline to lookup, mTLS, and the entire bounded response.
func (t *UserTransport) exchange(ctx context.Context, nodeID uuid.UUID, method, path string, command any) (*agentReply, error) {
	ctx, cancel := context.WithTimeout(ctx, userAgentTimeout)
	defer cancel()
	resp, err := t.requestAgent(ctx, nodeID, method, path, command)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	if method == http.MethodPost && path == wire.GREControlPath && greRefusalStatus(resp.StatusCode) {
		return nil, greAgentResponseError(resp, "control")
	}
	awgPost := method == http.MethodPost && (path == "/v2/reconcileUser" || path == "/v2/reconcileEntryUser" || path == "/v2/reconcileEntryUserGated" || path == "/v2/reconcileEntryUserProfiled")
	switch resp.StatusCode {
	case http.StatusNotFound, http.StatusMethodNotAllowed, http.StatusNotImplemented:
		if resp.StatusCode == http.StatusNotFound && awgPost {
			return nil, ErrAgentAWGUnsupported
		}
		return nil, fmt.Errorf("%w (HTTP %d)", ErrAgentUnsupported, resp.StatusCode)
	case http.StatusOK:
	case http.StatusServiceUnavailable:
		if !awgPost {
			return nil, fmt.Errorf("%w (HTTP %d)", ErrAgentUnconfirmed, resp.StatusCode)
		}
	case http.StatusConflict:
		if method != http.MethodPost {
			return nil, fmt.Errorf("%w (HTTP %d)", ErrAgentUnconfirmed, resp.StatusCode)
		}
	default:
		return nil, fmt.Errorf("%w (HTTP %d)", ErrAgentUnconfirmed, resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxUserAckBytes+1))
	if ctx.Err() != nil {
		return nil, fmt.Errorf("reconcile node user: %w", ctx.Err())
	}
	if err != nil || len(body) > maxUserAckBytes {
		return nil, ErrAgentUnconfirmed
	}
	if resp.StatusCode != http.StatusOK {
		fields, ok := agentFields(body, false, "error")
		if ok {
			code := agentString(fields["error"])
			switch {
			case method == http.MethodPost && path == wire.NativeGREPreparePath && resp.StatusCode == http.StatusConflict && code == "NATIVE_GRE_CONFLICT" && utf8.Valid(body):
				if exact, valid := agentFields(body, true, "error", "message"); valid && agentString(exact["message"]) != "" {
					return nil, ErrNativeGREPrepareConflict
				}
			case resp.StatusCode == http.StatusConflict && code == "ENTRY_STATE_CONFLICT":
				return nil, ErrAgentEntryStateConflict
			case resp.StatusCode == http.StatusServiceUnavailable && code == "AWG_CHECK_UNAVAILABLE" && utf8.Valid(body):
				return nil, ErrAgentAWGCheckUnavailable
			}
		}
		return nil, fmt.Errorf("%w (HTTP %d)", ErrAgentUnconfirmed, resp.StatusCode)
	}
	if !profileReceipt(path, resp.Header) {
		return nil, ErrAgentUnconfirmed
	}
	markers := resp.Header.Values("X-IceSlab-AWG-Check")
	return &agentReply{body: body, awgChecked: len(markers) == 1 && markers[0] == "1"}, nil
}

// requestAgent uses the registered node address and client-only identity.
func (t *UserTransport) requestAgent(ctx context.Context, nodeID uuid.UUID, method, path string, command any) (*http.Response, error) {
	return t.requestWithStatsAck(ctx, nodeID, method, path, command, "")
}

func (t *UserTransport) requestWithStatsAck(ctx context.Context, nodeID uuid.UUID, method, path string, command any, ack string) (*http.Response, error) {
	if nodeID == uuid.Nil {
		return nil, errInvalidUserCommand
	}
	target := t.pinned
	if target == nil {
		var err error
		target, err = t.nodes.transportTarget(ctx, nodeID, nil)
		if err != nil {
			return nil, err
		}
	}
	if target.node != nodeID {
		return nil, ErrAgentUnavailable
	}
	client, err := t.httpClient(target.material)
	if err != nil {
		return nil, err
	}
	var payload io.Reader
	if stream, ok := command.(*io.PipeReader); ok {
		payload = stream
	} else if command != nil {
		b, err := json.Marshal(command)
		if err != nil {
			return nil, errInvalidUserCommand
		}
		payload = bytes.NewReader(b)
	}
	endpoint := url.URL{Scheme: "https", Host: target.host, Path: path}
	req, err := http.NewRequestWithContext(ctx, method, endpoint.String(), payload)
	if err != nil {
		return nil, ErrAgentUnavailable
	}
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if ack != "" {
		req.Header.Set("X-Iceslab-Stats-Ack", ack)
	}
	// A stats reader can drain delta counters. Never let net/http replay its GET
	// after a reused idle connection fails before returning response headers.
	if path == "/stats" || path == "/healthz" || path == "/rotateCert/confirm" {
		base, ok := client.Transport.(*http.Transport)
		if !ok {
			return nil, ErrAgentUnavailable
		}
		one := base.Clone()
		one.DisableKeepAlives = true
		client = &http.Client{Transport: one, CheckRedirect: client.CheckRedirect}
	}
	resp, err := client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, fmt.Errorf("reconcile node user: %w", ctx.Err())
		}
		return nil, ErrAgentUnconfirmed
	}
	return resp, nil
}

func (n *Nodes) transportTarget(ctx context.Context, nodeID uuid.UUID, expected *string) (*inboundAgentTarget, error) {
	target, err := n.store.queries.UserTransportTarget(ctx, nodeID)
	if err != nil {
		if ctx.Err() != nil {
			return nil, fmt.Errorf("read agent transport target: %w", ctx.Err())
		}
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, ErrAgentUnavailable
		}
		return nil, errors.New("read node user transport target failed")
	}
	if target.PanelClientCertPem == nil || target.PanelClientKeyPem == nil || (expected != nil && *expected != target.Address) {
		return nil, ErrAgentUnavailable
	}
	host, err := agentAddress(target.Address)
	if err != nil {
		return nil, err
	}
	return &inboundAgentTarget{node: nodeID, host: host,
		material: panelClientMaterial{ca: target.CertPem, cert: *target.PanelClientCertPem, key: *target.PanelClientKeyPem}}, nil
}

// agentFields rejects duplicate required fields, missing keys and extra JSON.
// The legacy ACK allows additive metadata; the entry protocol has a closed schema.
// Never propagate a remote message or a JSON decoder error containing its body.
func agentFields(b []byte, strict bool, keys ...string) (map[string]json.RawMessage, bool) {
	d := json.NewDecoder(bytes.NewReader(b))
	first, err := d.Token()
	if err != nil || first != json.Delim('{') {
		return nil, false
	}
	out := make(map[string]json.RawMessage, len(keys))
	for d.More() {
		key, err := d.Token()
		k, ok := key.(string)
		if err != nil || !ok {
			return nil, false
		}
		var value json.RawMessage
		if d.Decode(&value) != nil {
			return nil, false
		}
		if !slices.Contains(keys, k) {
			if strict {
				return nil, false
			}
			continue
		}
		if _, dup := out[k]; dup {
			return nil, false
		}
		out[k] = value
	}
	end, err := d.Token()
	if err != nil || end != json.Delim('}') || len(out) != len(keys) {
		return nil, false
	}
	_, err = d.Token()
	return out, err == io.EOF
}

func agentString(v json.RawMessage) string {
	var s string
	if json.Unmarshal(v, &s) != nil {
		return ""
	}
	return s
}

func userAcknowledged(b []byte, cmd reconcileUserCommand, digest string) bool {
	keys := []string{"ok", "userId", "revision"}
	if digest != "" {
		keys = append(keys, "drawingDigest")
	}
	fields, ok := agentFields(b, digest != "", keys...)
	return ok && string(fields["ok"]) == "true" && agentString(fields["userId"]) == cmd.UserID &&
		string(fields["revision"]) == strconv.FormatInt(cmd.Revision, 10) &&
		(digest == "" || agentString(fields["drawingDigest"]) == digest)
}

// The CA public certificate and panel client's clientAuth-only leaf are shared
// across this panel's nodes. New material gets its own connection pool, so a
// rotated credential is used on the next call. Never present the CA as a leaf.
func (t *UserTransport) httpClient(m panelClientMaterial) (*http.Client, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.client != nil && t.material == m {
		return t.client, nil
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM([]byte(m.ca)) {
		return nil, ErrAgentUnavailable
	}
	pair, err := tls.X509KeyPair([]byte(m.cert), []byte(m.key))
	if err != nil {
		return nil, ErrAgentUnavailable
	}
	leaf, err := x509.ParseCertificate(pair.Certificate[0])
	if err != nil || leaf.IsCA || leaf.KeyUsage&x509.KeyUsageCertSign != 0 ||
		len(leaf.ExtKeyUsage) != 1 || leaf.ExtKeyUsage[0] != x509.ExtKeyUsageClientAuth {
		return nil, ErrAgentUnavailable
	}
	tr := &http.Transport{
		TLSClientConfig: &tls.Config{
			MinVersion:   tls.VersionTLS12,
			RootCAs:      roots,
			Certificates: []tls.Certificate{pair},
		},
		IdleConnTimeout:        30 * time.Second,
		MaxIdleConns:           32,
		MaxIdleConnsPerHost:    2,
		MaxResponseHeaderBytes: 32 << 10,
		DisableCompression:     true,
	}
	if t.client != nil {
		t.client.CloseIdleConnections()
	}
	t.material = m
	t.client = &http.Client{
		Transport:     tr,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	return t.client, nil
}

// ConnLog reads the node's summary of connection log sources.
func (t *UserTransport) ConnLog(ctx context.Context, address string) (json.RawMessage, error) {
	var report json.RawMessage
	if err := t.readNode(ctx, address, "/connLog", time.Minute, &report); err != nil {
		return nil, err
	}
	return report, nil
}

// ClearConnLog asks a recent agent to remove the connection lines it found.
func (t *UserTransport) ClearConnLog(ctx context.Context, address string) (json.RawMessage, error) {
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	host, err := agentAddress(address)
	if err != nil {
		return nil, err
	}
	identity, err := t.nodes.operatorIdentity(ctx, address)
	if err != nil {
		return nil, err
	}
	client, err := t.httpClient(identity)
	if err != nil {
		return nil, err
	}
	endpoint := url.URL{Scheme: "https", Host: host, Path: "/connLog/clear"}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint.String(), nil)
	if err != nil {
		return nil, ErrAgentUnavailable
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, ErrAgentUnavailable
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, &AgentError{Status: resp.StatusCode, Message: fmt.Sprintf("Node %s returned %d: %s", address, resp.StatusCode, http.StatusText(resp.StatusCode))}
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20+1))
	if err != nil || len(body) > 4<<20 || !json.Valid(body) {
		return nil, ErrAgentUnconfirmed
	}
	return json.RawMessage(body), nil
}

// UfwPorts reads the installed firewall's published rules.
func (t *UserTransport) UfwPorts(ctx context.Context, address string) (UfwPorts, error) {
	var ports UfwPorts
	if err := t.readNode(ctx, address, "/ufwPorts", 5*time.Second, &ports); err != nil {
		return UfwPorts{}, err
	}
	return ports, nil
}

func (t *UserTransport) readNode(ctx context.Context, address, path string, timeout time.Duration, dst any) error {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	host, err := agentAddress(address)
	if err != nil {
		return err
	}
	identity, err := t.nodes.operatorIdentity(ctx, address)
	if err != nil {
		return err
	}
	client, err := t.httpClient(identity)
	if err != nil {
		return err
	}
	endpoint := url.URL{Scheme: "https", Host: host, Path: path}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint.String(), nil)
	if err != nil {
		return ErrAgentUnavailable
	}
	resp, err := client.Do(req)
	if err != nil {
		return ErrAgentUnavailable
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return &AgentError{Status: resp.StatusCode, Message: fmt.Sprintf("Node %s returned %d: %s", address, resp.StatusCode, http.StatusText(resp.StatusCode))}
	}
	const maxReadBytes = 4 << 20
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxReadBytes+1))
	if err != nil || len(body) > maxReadBytes || json.Unmarshal(body, dst) != nil {
		return ErrAgentUnconfirmed
	}
	return nil
}

// CloseIdleConnections releases pooled node connections when the worker stops.
func (t *UserTransport) CloseIdleConnections() {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.client != nil {
		t.client.CloseIdleConnections()
	}
}

// InboundReceipt proves only the adapters named by the agent after an
// incomplete WireGuard retirement. It is never persisted or logged.
type InboundReceipt struct {
	InboundIDs []string
	Token      string
}

type InboundACK struct {
	Applied, Skipped     int
	RetirementPending    bool
	Confirmed            *InboundReceipt
	DaemonsRetired       bool      `json:"-"`
	RetirementGeneration uuid.UUID `json:"-"`
}

var ErrInboundAdapterFailed = errors.New("node adapter refused the inbound configuration")
var ErrInboundGeo = errors.New("node refused Geo assets")
var ErrInboundOwnership = errors.New("node requires a reconciled entry ownership handback")

// A generic success from a proxy or older handler is not a receipt.
func profileReceipt(path string, headers http.Header) bool {
	if !strings.HasSuffix(path, "Profiled") {
		return true
	}
	values := headers.Values("X-IceSlab-Chain-Profile")
	return len(values) == 1 && values[0] == "1"
}

// A legacy agent can keep its old policy yet install new inbounds. Bind
// scoped denials to a distinct route on the actual target, not cached health.
// Missing support must not trigger a retry through the legacy endpoint.
func scopedPolicyPath(path string, raw json.RawMessage, entry, handover bool) (string, error) {
	if len(raw) == 0 {
		return path, nil
	}
	var policy wire.NodePolicy
	if json.Unmarshal(raw, &policy) != nil {
		return "", errInvalidUserCommand
	}
	// Gated agents recognize VLESS routes but can lose the Chain
	// account on a domain override. Require support on this exact POST.
	if handover && len(policy.Rules) > 0 {
		return path + "Profiled", nil
	}
	for _, rule := range policy.Rules {
		if entry || rule.Action.Kind == wire.PolicyActionBlockUsers {
			return path + "Gated", nil
		}
	}
	return path, nil
}

func inboundUsesXray(in wire.InboundDto) bool {
	if in.Engine != "" {
		return in.Engine == wire.EngineXray
	}
	return effectiveHostEngine(string(in.Protocol), nil) == string(wire.EngineXray)
}

func requiresXraySockoptReceipt(in wire.InboundDto) bool {
	if !inboundUsesXray(in) || len(in.Config) == 0 {
		return false
	}
	var cfg struct {
		Network              string `json:"network"`
		TCPUserTimeout       *int   `json:"tcpUserTimeout"`
		TCPKeepAliveIdle     *int   `json:"tcpKeepAliveIdle"`
		TCPKeepAliveInterval *int   `json:"tcpKeepAliveInterval"`
	}
	if json.Unmarshal(in.Config, &cfg) != nil {
		return true
	}
	return strings.EqualFold(cfg.Network, "xhttp") || strings.EqualFold(cfg.Network, "splithttp") ||
		cfg.TCPUserTimeout != nil || cfg.TCPKeepAliveIdle != nil || cfg.TCPKeepAliveInterval != nil
}

func (t *UserTransport) ApplyInbounds(ctx context.Context, node uuid.UUID, req wire.ApplyInboundsRequest) (InboundACK, error) {
	ctx, cancel := context.WithTimeout(ctx, 35*time.Second)
	defer cancel()
	// A policy exception (including Direct) must not preempt the VLESS
	// profile gate. Both Xray drawings require the gate-aware handler.
	handover := req.Chain != nil && req.Chain.UserCore != nil && req.Chain.UserCore.Engine == "xray"
	entry := req.Cascade != nil && req.Cascade.Engine == "xray"
	path, err := scopedPolicyPath("/applyInbounds", req.Policy, entry, handover)
	if err != nil {
		return InboundACK{}, err
	}
	// All guarded adapters resolve to Xray, so protocol identifies each pair.
	sockoptAdapters := make(map[wire.ProtocolName]bool)
	for _, in := range req.Inbounds {
		if requiresXraySockoptReceipt(in) {
			sockoptAdapters[in.Protocol] = true
		}
	}
	resp, err := t.requestAgent(ctx, node, http.MethodPost, path, req)
	if err != nil {
		return InboundACK{}, err
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if err != nil || len(body) == 64<<10 {
		return InboundACK{}, ErrAgentUnconfirmed
	}
	switch resp.StatusCode {
	case http.StatusOK:
		if !profileReceipt(path, resp.Header) {
			return InboundACK{}, ErrAgentUnconfirmed
		}
		fields, ok := agentFields(body, false, "ok", "applied", "skipped")
		applied, e1 := strconv.Atoi(string(fields["applied"]))
		skipped, e2 := strconv.Atoi(string(fields["skipped"]))
		if ok && string(fields["ok"]) == "true" && e1 == nil && e2 == nil && applied >= 0 && skipped >= 0 &&
			applied <= len(req.Inbounds) && skipped == len(req.Inbounds)-applied {
			if len(sockoptAdapters) != 0 {
				values := resp.Header.Values("X-IceSlab-Xray-Sockopt")
				if skipped != 0 || len(values) != 1 || values[0] != "v1" {
					return InboundACK{}, ErrAgentUnconfirmed
				}
			}
			retired := resp.Header.Values("X-Iceslab-Retired")
			ack := InboundACK{
				Applied: applied, Skipped: skipped,
				DaemonsRetired: req.Inbounds != nil && len(req.Inbounds) == 0 && len(retired) == 1 && retired[0] == "v1",
			}
			if generations := resp.Header.Values("X-Iceslab-Retired-Generation"); ack.DaemonsRetired && len(generations) == 1 {
				id, err := uuid.Parse(generations[0])
				if err == nil && id != uuid.Nil && id.String() == generations[0] {
					ack.RetirementGeneration = id
				}
			}
			return ack, nil
		}
	case http.StatusServiceUnavailable, http.StatusInternalServerError:
		fields, ok := agentFields(body, false, "error")
		if ok {
			switch agentString(fields["error"]) {
			case "ADAPTER_FAILED":
				return InboundACK{}, ErrInboundAdapterFailed
			case "AWG_RETIREMENT_PENDING":
				if resp.StatusCode == http.StatusServiceUnavailable && profileReceipt(path, resp.Header) {
					return InboundACK{RetirementPending: true, Confirmed: confirmedFromAgent(body, req.Inbounds, sockoptAdapters)}, nil
				}
			}
		}
	case http.StatusConflict:
		fields, ok := agentFields(body, false, "error")
		if ok {
			if code := agentString(fields["error"]); code == "GEO_MISSING" || code == "GEO_UNSUPPORTED" {
				return InboundACK{}, fmt.Errorf("%w: %s", ErrInboundGeo, code)
			}
		}
		return InboundACK{}, ErrInboundOwnership
	case http.StatusNotFound, http.StatusMethodNotAllowed:
		return InboundACK{}, ErrAgentUnsupported
	}
	return InboundACK{}, ErrAgentUnconfirmed
}

func confirmedFromAgent(body []byte, inbounds []wire.InboundDto, sockoptAdapters map[wire.ProtocolName]bool) *InboundReceipt {
	fields, ok := agentFields(body, false, "rosterReceipt", "confirmedInboundIds")
	token := agentString(fields["rosterReceipt"])
	var ids []string
	if !ok || strings.TrimSpace(token) == "" || len(token) > 256 || json.Unmarshal(fields["confirmedInboundIds"], &ids) != nil ||
		len(ids) == 0 || len(ids) > len(inbounds) {
		return nil
	}
	requested := make(map[string]bool, len(inbounds))
	for _, in := range inbounds {
		if in.Protocol != "amneziawg" {
			// The token binds the full scope. If it includes an adapter
			// requiring N3 proof, discard it rather than narrowing the IDs.
			guarded := sockoptAdapters[in.Protocol] && inboundUsesXray(in)
			allowed, exists := requested[in.ID]
			requested[in.ID] = !guarded && (!exists || allowed)
		}
	}
	for _, id := range ids {
		if !requested[id] || id == "" {
			return nil
		}
		delete(requested, id)
	}
	return &InboundReceipt{InboundIDs: ids, Token: token}
}

// MembershipRevisionRequired identifies only the validated ordinary bulk rows
// that an agent fenced. Never include the roster or agent body in a job error.
type MembershipRevisionRequired struct {
	UserIDs []uuid.UUID
}

func (*MembershipRevisionRequired) Error() string { return "node requires versioned membership" }
func (*MembershipRevisionRequired) Unwrap() error { return ErrAgentUnconfirmed }

// AddInboundRoster confirms one exact batch. A receipt switches to the
// bounded agent operation; there is no fallback to the ordinary endpoint.
func (t *UserTransport) AddInboundRoster(ctx context.Context, node uuid.UUID, users []wire.AddUserRequest, receipt *InboundReceipt) error {
	if len(users) == 0 || len(users) > 250 {
		return errInvalidUserCommand
	}
	ids := make([]uuid.UUID, len(users))
	seen := make(map[uuid.UUID]bool, len(users))
	for i, user := range users {
		id, err := uuid.Parse(user.UserID)
		if err != nil || id == uuid.Nil || id.String() != user.UserID || seen[id] {
			return errInvalidUserCommand
		}
		seen[id] = true
		ids[i] = id
	}
	ctx, cancel := context.WithTimeout(ctx, userAgentTimeout)
	defer cancel()
	path := "/addUsers"
	base := wire.AddUsersRequest{Users: users}
	var request any = base
	if receipt != nil {
		path = "/v2/addConfirmedUsers"
		request = struct {
			wire.AddUsersRequest
			IDs     []string `json:"onlyInboundIds"`
			Receipt string   `json:"rosterReceipt"`
		}{base, receipt.InboundIDs, receipt.Token}
	}
	resp, err := t.requestAgent(ctx, node, http.MethodPost, path, request)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		if resp.StatusCode == http.StatusNotFound {
			return ErrAgentUnsupported
		}
		return ErrAgentUnconfirmed
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 128<<10))
	if err != nil || len(body) == 128<<10 {
		return ErrAgentUnconfirmed
	}
	return checkInboundRoster(body, ids, receipt != nil)
}

func checkInboundRoster(body []byte, ids []uuid.UUID, bounded bool) error {
	fields, valid := agentFields(body, true, "results")
	var results []json.RawMessage
	if !valid || json.Unmarshal(fields["results"], &results) != nil || len(results) != len(ids) {
		return ErrAgentUnconfirmed
	}
	var refused []uuid.UUID
	for i, row := range results {
		fields, ok := agentFields(row, true, "userId", "ok")
		if ok && string(fields["ok"]) == "true" && agentString(fields["userId"]) == ids[i].String() {
			continue
		}
		// A bounded receipt must never authorize an ordinary reconcile.
		fields, ok = agentFields(row, true, "userId", "ok", "error")
		if bounded || !ok || string(fields["ok"]) != "false" || agentString(fields["userId"]) != ids[i].String() ||
			agentString(fields["error"]) != "MEMBERSHIP_REVISION_REQUIRED" {
			return ErrAgentUnconfirmed
		}
		refused = append(refused, ids[i])
	}
	// Validate every row before allowing even one retry.
	if len(refused) != 0 {
		return &MembershipRevisionRequired{UserIDs: refused}
	}
	return nil
}

// PollHealth verifies the server leaf and uses the client identity pinned by the installed agent.
func (t *UserTransport) PollHealth(ctx context.Context, nodeID uuid.UUID) (PollHealth, error) {
	var h PollHealth
	cert, e := t.pollRead(ctx, nodeID, "/healthz", 2<<20, &h)
	if e != nil {
		return PollHealth{}, e
	}
	if !h.validate() {
		return PollHealth{}, ErrAgentUnconfirmed
	}
	h.presentedUntil = cert
	return h, nil
}

// PollStats reads once. Hold the metering lease before calling, even on an idle node.
func (t *UserTransport) PollStats(ctx context.Context, nodeID uuid.UUID) (PollStats, error) {
	var s pollStatsWire
	_, e := t.pollRead(ctx, nodeID, "/stats", 64<<20, &s)
	if e != nil {
		return PollStats{}, e
	}
	return s.stats()
}

// ConfirmStats releases the agent journal after the receipt is durable.
// A failed confirmation is harmless: the next GET carries the same receipt.
func (t *UserTransport) ConfirmStats(ctx context.Context, id, observation uuid.UUID) error {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	resp, err := t.requestWithStatsAck(ctx, id, http.MethodPost, "/stats", nil, hex.EncodeToString(observation[:]))
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusNoContent {
		return ErrAgentUnconfirmed
	}
	return nil
}

// PollStatsAfter acknowledges only a committed observation. A legacy node or a
// read with no destructive counters supplies no ID; the lease remains the receipt.
func (t *UserTransport) PollStatsAfter(ctx context.Context, id uuid.UUID, previous *uuid.UUID) (PollStats, uuid.UUID, error) {
	ack := "initial"
	if previous != nil {
		ack = hex.EncodeToString(previous[:])
	}
	var wire pollStatsWire
	var observation uuid.UUID
	_, err := t.pollReadWithAck(ctx, id, "/stats", 64<<20, &wire, ack, &observation)
	if err != nil {
		return PollStats{}, uuid.Nil, err
	}
	stats, err := wire.stats()
	if err != nil {
		return PollStats{}, uuid.Nil, err
	}
	return stats, observation, nil
}

func (t *UserTransport) pollRead(ctx context.Context, id uuid.UUID, path string, limit int64, dst any) (time.Time, error) {
	return t.pollReadWithAck(ctx, id, path, limit, dst, "", nil)
}

func (t *UserTransport) pollReadWithAck(ctx context.Context, id uuid.UUID, path string, limit int64, dst any, ack string, observation *uuid.UUID) (time.Time, error) {
	var end time.Time
	ctx, cancel := context.WithTimeout(ctx, userAgentTimeout)
	defer cancel()
	res, e := t.requestWithStatsAck(ctx, id, http.MethodGet, path, nil, ack)
	if e != nil {
		return end, e
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode != http.StatusOK {
		return end, &AgentError{Status: res.StatusCode, Message: fmt.Sprintf("HTTP %d %s", res.StatusCode, http.StatusText(res.StatusCode))}
	}
	if versions := res.Header.Values("X-Iceslab-Stats-Delivery"); observation != nil && len(versions) > 0 {
		if len(versions) != 1 || versions[0] != "journal-v1" || res.Header.Get("X-Iceslab-Stats-Id") == "" {
			return end, ErrAgentUnconfirmed
		}
	}
	if values := res.Header.Values("X-Iceslab-Stats-Id"); observation != nil && len(values) > 0 {
		value := values[0]
		if len(values) != 1 || len(value) != 32 || value == ack {
			return end, ErrAgentUnconfirmed
		}
		if _, err := hex.Decode(observation[:], []byte(value)); err != nil || *observation == uuid.Nil || value != hex.EncodeToString(observation[:]) {
			return end, ErrAgentUnconfirmed
		}
	}
	if res.ContentLength > limit {
		return end, ErrAgentUnconfirmed
	}
	data, e := io.ReadAll(io.LimitReader(res.Body, limit+1))
	if ctx.Err() != nil {
		return end, fmt.Errorf("poll node: %w", ctx.Err())
	}
	budget := 16384
	if path == "/stats" {
		budget = 1 << 20
	}
	if e != nil || int64(len(data)) > limit || !utf8.Valid(data) || !withinPollBudget(data, budget) || json.Unmarshal(data, dst) != nil {
		return end, ErrAgentUnconfirmed
	}
	if res.TLS == nil || len(res.TLS.VerifiedChains) == 0 || len(res.TLS.PeerCertificates) == 0 {
		return end, ErrAgentUnconfirmed
	}
	return res.TLS.PeerCertificates[0].NotAfter, nil
}

// PollMetrics reads host counters over the registered mTLS connection. A slow
// metrics endpoint has its own three-second budget independent of /stats and /healthz.
func (t *UserTransport) PollMetrics(ctx context.Context, nodeID uuid.UUID) (HostMetrics, error) {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	var wire metricsWire
	if _, e := t.pollRead(ctx, nodeID, "/metrics", 64<<10, &wire); e != nil {
		return HostMetrics{}, e
	}
	return HostMetrics(wire), nil
}

// ListAssets reads GET /assets over the pinned/registered mTLS transport.
func (t *UserTransport) ListAssets(ctx context.Context, nodeID uuid.UUID) ([]AssetFile, error) {
	resp, err := t.requestAsset(ctx, nodeID, http.MethodGet, "/assets", nil, "")
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode == http.StatusNotFound {
		return nil, ErrAgentUnsupported
	}
	if resp.StatusCode != http.StatusOK {
		return nil, ErrAgentUnconfirmed
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxAssetBytes+1))
	if err != nil || len(body) > maxAssetBytes {
		return nil, ErrAgentUnconfirmed
	}
	var out assetListResponse
	if !decodeAssetJSON(body, &out) || out.Files == nil {
		return nil, ErrAgentUnconfirmed
	}
	seen := make(map[string]struct{}, len(out.Files))
	for i := range out.Files {
		if !validAssetFile(out.Files[i]) {
			return nil, ErrAgentUnconfirmed
		}
		if _, ok := seen[out.Files[i].Name]; ok {
			return nil, ErrAgentUnconfirmed
		}
		seen[out.Files[i].Name] = struct{}{}
	}
	return out.Files, nil
}

// PutAsset writes one complete asset using PUT /assets/{name}. The hash is
// checked before any network request and again against the agent's response.
func (t *UserTransport) PutAsset(ctx context.Context, nodeID uuid.UUID, name string, body []byte, sha256Hex string) (AssetFile, error) {
	if !ValidAssetName(name) || len(body) > maxAssetBytes || !validAssetSHA(sha256Hex) {
		return AssetFile{}, errInvalidAssetCommand
	}
	hash := sha256.Sum256(body)
	got := hex.EncodeToString(hash[:])
	if strings.ToLower(sha256Hex) != got {
		return AssetFile{}, errInvalidAssetCommand
	}
	path := "/assets/" + name
	resp, err := t.requestAsset(ctx, nodeID, http.MethodPut, path, body, got)
	if err != nil {
		return AssetFile{}, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode == http.StatusNotFound {
		return AssetFile{}, ErrAgentUnsupported
	}
	if resp.StatusCode != http.StatusOK {
		return AssetFile{}, ErrAgentUnconfirmed
	}
	reply, err := io.ReadAll(io.LimitReader(resp.Body, 16<<10+1))
	if err != nil || len(reply) > 16<<10 {
		return AssetFile{}, ErrAgentUnconfirmed
	}
	var out AssetFile
	if !decodeAssetJSON(reply, &out) || out.Name != name || out.Sha256 != got || out.Size != int64(len(body)) {
		return AssetFile{}, ErrAgentUnconfirmed
	}
	return out, nil
}

// requestAsset is the raw-body sibling of requestAgent. Keeping it separate
// prevents []byte from being JSON/base64 encoded while preserving the same
// registered-address and client-certificate selection rules.
func (t *UserTransport) requestAsset(ctx context.Context, nodeID uuid.UUID, method, path string, body []byte, sha256Hex string) (*http.Response, error) {
	if nodeID == uuid.Nil {
		return nil, errInvalidAssetCommand
	}
	target := t.pinned
	if target == nil {
		var err error
		target, err = t.nodes.transportTarget(ctx, nodeID, nil)
		if err != nil {
			return nil, err
		}
	}
	if target.node != nodeID {
		return nil, ErrAgentUnavailable
	}
	client, err := t.httpClient(target.material)
	if err != nil {
		return nil, err
	}
	endpoint := url.URL{Scheme: "https", Host: target.host, Path: path}
	isPut := method == http.MethodPut
	var reader io.Reader
	if isPut {
		reader = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, endpoint.String(), reader)
	if err != nil {
		return nil, ErrAgentUnavailable
	}
	if isPut {
		req.Header.Set("Content-Type", "application/octet-stream")
		req.Header.Set("X-Content-Sha256", sha256Hex)
	}
	if path == "/assets" {
		if tr, ok := client.Transport.(*http.Transport); ok {
			one := tr.Clone()
			one.DisableKeepAlives = true
			client = &http.Client{Transport: one, CheckRedirect: client.CheckRedirect, Timeout: client.Timeout}
		}
	}
	resp, err := client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, fmt.Errorf("read node assets: %w", ctx.Err())
		}
		return nil, ErrAgentUnconfirmed
	}
	return resp, nil
}

func (t *UserTransport) CoreInstallation(ctx context.Context, nodeID, jobID uuid.UUID) (CoreInstallation, error) {
	res, err := t.requestAgent(ctx, nodeID, http.MethodGet, "/core-installations/"+jobID.String(), nil)
	if err != nil {
		return CoreInstallation{}, err
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode != http.StatusOK {
		if res.StatusCode == http.StatusNotFound {
			body, readErr := io.ReadAll(io.LimitReader(res.Body, 1<<20))
			if readErr == nil && len(body) <= 1<<20 && coreInstallationFailureCode(body) == "INSTALL_NOT_FOUND" {
				return CoreInstallation{}, fmt.Errorf("%w (HTTP 404)", ErrCoreInstallationNotFound)
			}
		}
		return CoreInstallation{}, fmt.Errorf("core installation status HTTP %d", res.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	if err != nil || len(body) > 1<<20 {
		return CoreInstallation{}, ErrAgentUnconfirmed
	}
	var out CoreInstallation
	if json.Unmarshal(body, &out) != nil || out.ID != jobID.String() || out.Engine == "" || out.Status == "" {
		return CoreInstallation{}, ErrAgentUnconfirmed
	}
	return out, nil
}

func coreInstallationFailureCode(body []byte) string {
	var failure struct {
		Error string `json:"error"`
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.DisallowUnknownFields()
	if dec.Decode(&failure) != nil || dec.Decode(new(any)) != io.EOF {
		return ""
	}
	return failure.Error
}

func (t *UserTransport) SubmitCoreInstallation(ctx context.Context, nodeID, jobID uuid.UUID, in SubmitCoreInstallationInput) (CoreInstallation, error) {
	res, err := t.requestAgent(ctx, nodeID, http.MethodPut, "/core-installations/"+jobID.String(), in)
	if err != nil {
		return CoreInstallation{}, err
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode != http.StatusOK {
		if res.StatusCode == http.StatusNotFound || res.StatusCode == http.StatusMethodNotAllowed {
			return CoreInstallation{}, fmt.Errorf("%w (HTTP %d)", ErrAgentUnsupported, res.StatusCode)
		}
		return CoreInstallation{}, fmt.Errorf("submit core installation HTTP %d", res.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	if err != nil || len(body) > 1<<20 {
		return CoreInstallation{}, ErrAgentUnconfirmed
	}
	var out CoreInstallation
	if json.Unmarshal(body, &out) != nil || out.ID != jobID.String() || out.Engine == "" || out.Status == "" {
		return CoreInstallation{}, ErrAgentUnconfirmed
	}
	return out, nil
}

func (t *UserTransport) LiveSessions(ctx context.Context, nodeID uuid.UUID) (LiveSessions, error) {
	var cancel context.CancelFunc
	ctx, cancel = context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	var out LiveSessions
	resp, err := t.requestAgent(ctx, nodeID, http.MethodGet, "/sessions", nil)
	if err != nil {
		return LiveSessions{}, fmt.Errorf("read live sessions: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode/100 != 2 {
		return LiveSessions{}, SessionHTTPError{Status: resp.StatusCode}
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20+1))
	if err != nil {
		return LiveSessions{}, fmt.Errorf("read sessions response: %w", err)
	}
	if len(raw) > 8<<20 {
		return LiveSessions{}, fmt.Errorf("sessions response too large")
	}
	if err := validateLiveSessionsEnvelope(raw); err != nil {
		return LiveSessions{}, err
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return LiveSessions{}, fmt.Errorf("decode sessions response: %w", err)
	}
	return out, nil
}

func (t *UserTransport) RestartSession(ctx context.Context, nodeID uuid.UUID, in RestartSessionInput) (RestartSessionResult, error) {
	var cancel context.CancelFunc
	ctx, cancel = context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	var out RestartSessionResult
	resp, err := t.requestAgent(ctx, nodeID, http.MethodPost, "/sessions/restart", in)
	if err != nil {
		return RestartSessionResult{}, fmt.Errorf("restart sessions: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode/100 != 2 {
		return RestartSessionResult{}, SessionHTTPError{Status: resp.StatusCode}
	}
	if err := readRestartResult(resp.Body, &out); err != nil {
		return RestartSessionResult{}, err
	}
	return out, nil
}

// PollTorrentObservations reads the node's bounded torrent report. Validation
// is deliberately strict because these values become durable metering rows.
func (t *UserTransport) PollTorrentObservations(ctx context.Context, nodeID uuid.UUID, recording bool) (TorrentObservation, time.Time, error) {
	ctx, cancel := context.WithTimeout(ctx, userAgentTimeout)
	defer cancel()
	res, err := t.requestAgent(ctx, nodeID, http.MethodPost, "/torrent-observations", struct {
		Recording bool `json:"recording"`
	}{recording})
	if err != nil {
		return TorrentObservation{}, time.Time{}, err
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode != http.StatusOK || res.ContentLength > 2<<20 || res.TLS == nil || len(res.TLS.PeerCertificates) == 0 {
		return TorrentObservation{}, time.Time{}, ErrAgentUnconfirmed
	}
	var out TorrentObservation
	dec := json.NewDecoder(io.LimitReader(res.Body, 2<<20))
	if err := dec.Decode(&out); err != nil || len(out.Samples) > 8192 {
		return TorrentObservation{}, time.Time{}, ErrAgentUnconfirmed
	}
	now := time.Now().Unix()
	for _, s := range out.Samples {
		if len(s.ID) != 32 || strings.TrimSpace(s.ID) != s.ID {
			return TorrentObservation{}, time.Time{}, ErrAgentUnconfirmed
		}
		if _, err := hex.DecodeString(s.ID); err != nil || s.UserID == uuid.Nil || s.Count < 1 || s.Count > 2147483647 || s.At < now-180 || s.At > now+2 {
			return TorrentObservation{}, time.Time{}, ErrAgentUnconfirmed
		}
	}
	return out, res.TLS.PeerCertificates[0].NotAfter, nil
}

// SendGRECommand uses the registered mTLS identity for precisely node.
// It verifies the echo before returning it to the persisted pair barrier.
func (t *UserTransport) SendGRECommand(ctx context.Context, node uuid.UUID, command wire.GRECommand, deadline time.Time) (wire.GREACK, error) {
	var ack wire.GREACK
	if node == uuid.Nil || node != command.NodeID || deadline.IsZero() {
		return ack, ErrAgentUnconfirmed
	}
	ctx, cancel := context.WithDeadline(ctx, deadline)
	defer cancel()
	reply, err := t.exchange(ctx, node, http.MethodPost, wire.GREControlPath, command)
	if err != nil {
		return ack, err
	}
	keys := []string{"linkId", "revision", "attemptId", "nodeId", "peerNodeId", "generation", "peerGeneration", "phase"}
	if command.Command != wire.GRERemove {
		keys = append(keys, "expiresAt")
	}
	if _, ok := agentFields(reply.body, true, keys...); !ok || json.Unmarshal(reply.body, &ack) != nil || ack.GREIdentity != command.GREIdentity {
		return wire.GREACK{}, ErrAgentUnconfirmed
	}
	return ack, nil
}

// ReadGREGeneration checks the generation of the registered mTLS endpoint.
func (t *UserTransport) ReadGREGeneration(ctx context.Context, node uuid.UUID) (wire.GREGeneration, error) {
	var g wire.GREGeneration
	reply, err := t.exchange(ctx, node, http.MethodGet, wire.GREGenerationPath, nil)
	if err != nil {
		return g, err
	}
	if _, ok := agentFields(reply.body, true, "nodeId", "generation"); !ok ||
		json.Unmarshal(reply.body, &g) != nil || g.NodeID != node || g.Generation == uuid.Nil {
		return wire.GREGeneration{}, ErrAgentUnconfirmed
	}
	return g, nil
}

// AdmitGREIntent installs the frozen local intent. The request is safe to
// retry with the same identity, material and lease cap.
func (t *UserTransport) AdmitGREIntent(ctx context.Context, node uuid.UUID, intent wire.GREAdmittedIntent, deadline time.Time) error {
	if node == uuid.Nil || intent.NodeID != node || deadline.IsZero() {
		return ErrAgentUnconfirmed
	}
	ctx, cancel := context.WithDeadline(ctx, deadline)
	defer cancel()
	resp, err := t.requestAgent(ctx, node, http.MethodPost, wire.GREIntentPath, intent)
	if err != nil {
		return fmt.Errorf("send GRE intent: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusNoContent {
		return greAgentResponseError(resp, "intent")
	}
	return nil
}

// AdmitGREProof delivers short-lived evidence over the registered node's
// authenticated mTLS connection. The agent must match its boot generation.
func (t *UserTransport) AdmitGREProof(ctx context.Context, node uuid.UUID, bundle wire.GREProofBundle, deadline time.Time) error {
	if node == uuid.Nil || node != bundle.NodeID || bundle.Generation == uuid.Nil || !time.Now().Before(deadline) {
		return ErrAgentUnconfirmed
	}
	ctx, cancel := context.WithDeadline(ctx, deadline)
	defer cancel()
	resp, err := t.requestAgent(ctx, node, http.MethodPost, wire.GREProofPath, bundle)
	if err != nil {
		return fmt.Errorf("send GRE proof: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusNoContent {
		return greAgentResponseError(resp, "proof")
	}
	return nil
}

// ErrGREAgentRefused marks a recognized negative response from the authenticated GRE endpoint.
// A missing response or invalid ACK is still only ErrAgentUnconfirmed.
var ErrGREAgentRefused = fmt.Errorf("%w: GRE operation refused", ErrAgentUnconfirmed)

func greRefusalStatus(status int) bool {
	switch status {
	case http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden, http.StatusConflict:
		return true
	default:
		return false
	}
}

func greAgentResponseError(resp *http.Response, operation string) error {
	cause := ErrAgentUnconfirmed
	if greRefusalStatus(resp.StatusCode) {
		body, err := io.ReadAll(io.LimitReader(resp.Body, maxUserAckBytes+1))
		if err == nil && len(body) <= maxUserAckBytes {
			if fields, ok := agentFields(body, false, "error"); ok &&
				greRefusalCode(resp.StatusCode, operation, agentString(fields["error"])) {
				cause = ErrGREAgentRefused
			}
		}
	}
	return fmt.Errorf("%w: GRE %s HTTP %d", cause, operation, resp.StatusCode)
}

func greRefusalCode(status int, operation, code string) bool {
	switch status {
	case http.StatusBadRequest:
		return code == "GRE_INVALID"
	case http.StatusUnauthorized:
		return code == "GRE_UNAUTHORIZED"
	case http.StatusForbidden:
		return code == "GRE_IDENTITY_MISMATCH"
	case http.StatusConflict:
		switch operation {
		case "control":
			return code == "GRE_NOT_ADMITTED" || code == "GRE_STALE" || code == "GRE_REFUSED"
		case "intent":
			return code == "GRE_NOT_ADMITTED" || code == "GRE_STALE"
		case "proof":
			return code == "GRE_UNVERIFIED"
		}
	}
	return false
}

// ReconcilePersonalSource sends one already-authorized personal source grant
// over the registered mTLS identity. It deliberately does not use exchange:
// this route accepts exactly HTTP 200 and never treats 409 as an ACK.
func (t *UserTransport) ReconcilePersonalSource(ctx context.Context, nodeID uuid.UUID, cmd wire.PersonalSourceCommand) error {
	if err := cmd.Validate(time.Now().UTC()); err != nil || nodeID == uuid.Nil {
		return wire.ErrInvalidPersonalSourceCommand
	}
	ctx, cancel := context.WithTimeout(ctx, userAgentTimeout)
	defer cancel()
	resp, err := t.requestAgent(ctx, nodeID, http.MethodPost, wire.PersonalSourcePath, cmd)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		switch resp.StatusCode {
		case http.StatusNotFound, http.StatusMethodNotAllowed, http.StatusNotImplemented:
			return ErrAgentPersonalSourceUnsupported
		case http.StatusConflict:
			return ErrAgentPersonalSourceStale
		default:
			return ErrAgentUnconfirmed
		}
	}
	body, readErr := io.ReadAll(io.LimitReader(resp.Body, maxUserAckBytes+1))
	if ctx.Err() != nil {
		return fmt.Errorf("reconcile personal source: %w", ctx.Err())
	}
	if readErr != nil || len(body) > maxUserAckBytes {
		return ErrAgentUnconfirmed
	}
	if _, ok := agentFields(body, true, "ok", "userId", "revision", "bindingId", "leaseId", "leaseVersion", "expiresAt"); !ok {
		return ErrAgentUnconfirmed
	}
	var ack wire.PersonalSourceACK
	if json.Unmarshal(body, &ack) != nil || !ack.Matches(cmd) {
		return ErrAgentUnconfirmed
	}
	if err := cmd.Validate(time.Now().UTC()); err != nil {
		return ErrAgentUnconfirmed
	}
	return nil
}

// ReconcileAWGDevices sends one complete, already-authorized AWG device
// snapshot over the registered or render-pinned mTLS identity. The request is
// marshalled once and sent as RawMessage so the returned digest is over the
// exact bytes put on the wire.
func (t *UserTransport) ReconcileAWGDevices(ctx context.Context, nodeID uuid.UUID, cmd wire.AWGDeviceSnapshot) error {
	if nodeID == uuid.Nil {
		return wire.ErrInvalidAWGDeviceSnapshot
	}
	if err := cmd.Validate(); err != nil {
		return fmt.Errorf("validate AWG device snapshot: %w", err)
	}
	raw, err := json.Marshal(cmd)
	if err != nil {
		return wire.ErrInvalidAWGDeviceSnapshot
	}
	digest := wire.AWGDeviceSnapshotDigest(raw)
	ctx, cancel := context.WithTimeout(ctx, userAgentTimeout)
	defer cancel()
	resp, err := t.requestAgent(ctx, nodeID, http.MethodPost, wire.AWGDevicesPath, json.RawMessage(raw))
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		switch resp.StatusCode {
		case http.StatusNotFound, http.StatusMethodNotAllowed, http.StatusNotImplemented:
			return ErrAgentAWGDevicesUnsupported
		case http.StatusConflict:
			return ErrAgentAWGDevicesStale
		default:
			return ErrAgentUnconfirmed
		}
	}
	body, readErr := io.ReadAll(io.LimitReader(resp.Body, maxUserAckBytes+1))
	if ctx.Err() != nil {
		return fmt.Errorf("reconcile AWG devices: %w", ctx.Err())
	}
	if readErr != nil || len(body) > maxUserAckBytes {
		return ErrAgentUnconfirmed
	}
	if _, ok := agentFields(body, true, "ok", "userId", "profileId", "bindingId", "version", "digest"); !ok {
		return ErrAgentUnconfirmed
	}
	var ack wire.AWGDeviceSnapshotACK
	if json.Unmarshal(body, &ack) != nil || !ack.OK || ack.UserID != cmd.UserID ||
		ack.ProfileID != cmd.ProfileID || ack.BindingID != cmd.BindingID || ack.Version != cmd.Version ||
		ack.Digest != digest {
		return ErrAgentUnconfirmed
	}
	return nil
}

// ReconcileAWGDeviceLease sends one scoped, time-bounded AWG command. An
// unsupported agent or an uncertain acknowledgement never falls back to v2.
func (t *UserTransport) ReconcileAWGDeviceLease(ctx context.Context, nodeID uuid.UUID, cmd wire.AWGDeviceLease) error {
	if nodeID == uuid.Nil {
		return wire.ErrInvalidAWGDeviceSnapshot
	}
	if err := cmd.ValidateDelivery(time.Now().UTC()); err != nil {
		return fmt.Errorf("validate AWG device lease: %w", err)
	}
	raw, err := json.Marshal(cmd)
	if err != nil {
		return wire.ErrInvalidAWGDeviceSnapshot
	}

	ctx, cancel := context.WithTimeout(ctx, userAgentTimeout)
	defer cancel()
	target, err := t.leaseTarget(ctx, nodeID)
	if err != nil {
		return err
	}
	resp, err := t.postAWGDeviceLease(ctx, target, wire.AWGDeviceLeasePath, raw)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	switch resp.StatusCode {
	case http.StatusOK:
	case http.StatusNotFound, http.StatusMethodNotAllowed, http.StatusNotImplemented:
		return ErrAgentAWGDevicesUnsupported
	case http.StatusConflict:
		return ErrAgentAWGDevicesStale
	default:
		return ErrAgentUnconfirmed
	}
	body, readErr := io.ReadAll(io.LimitReader(resp.Body, maxUserAckBytes+1))
	if ctx.Err() != nil {
		return fmt.Errorf("reconcile AWG device lease: %w", ctx.Err())
	}
	if readErr != nil || len(body) > maxUserAckBytes {
		return ErrAgentUnconfirmed
	}
	fields, ok := agentFields(body, true, "ok", "userId", "profileId", "bindingId", "version", "digest", "expiresAt")
	if !ok {
		return ErrAgentUnconfirmed
	}
	for _, value := range fields {
		if string(value) == "null" {
			return ErrAgentUnconfirmed
		}
	}
	var ack wire.AWGDeviceLeaseACK
	if json.Unmarshal(body, &ack) != nil || !ack.Matches(cmd, raw, time.Now().UTC()) {
		return ErrAgentUnconfirmed
	}
	return nil
}

func (t *UserTransport) CheckAWGDeviceLease(ctx context.Context, node, profile, binding uuid.UUID, digest string) (LeaseTargetCheck, error) {
	if node == uuid.Nil || profile == uuid.Nil || binding == uuid.Nil || !validEntryDigest(digest) {
		return nil, ErrAgentUnconfirmed
	}
	ctx, cancel := context.WithTimeout(ctx, userAgentTimeout)
	defer cancel()
	target, err := t.leaseTarget(ctx, node)
	if err != nil {
		return nil, err
	}
	raw, err := json.Marshal(map[string]string{"profileId": profile.String(), "bindingId": binding.String(), "bindingDigest": digest, "nonce": uuid.NewString()})
	if err != nil {
		return nil, ErrAgentUnconfirmed
	}
	resp, err := t.postAWGDeviceLease(ctx, target, "/v3/checkAWGDeviceLease", raw)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, ErrAgentUnconfirmed
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxUserAckBytes+1))
	if err != nil || len(body) > maxUserAckBytes || ctx.Err() != nil {
		return nil, ErrAgentUnconfirmed
	}
	fields, ok := agentFields(body, true, "ok", "digest")
	var receipt string
	if !ok || string(fields["ok"]) != "true" || json.Unmarshal(fields["digest"], &receipt) != nil || receipt != wire.AWGDeviceSnapshotDigest(raw) {
		return nil, ErrAgentUnconfirmed
	}
	return func(ctx context.Context, nodes *Nodes) error {
		current, err := nodes.transportTarget(ctx, node, nil)
		if err != nil || *current != *target {
			return ErrAgentUnconfirmed
		}
		return nil
	}, nil
}

func (t *UserTransport) postAWGDeviceLease(ctx context.Context, target *inboundAgentTarget, path string, raw []byte) (*http.Response, error) {
	return t.postAWG(ctx, target, path, raw, nil)
}

func (t *UserTransport) postAWG(ctx context.Context, target *inboundAgentTarget, path string, raw []byte, leaf *[32]byte) (*http.Response, error) {
	client, err := t.httpClient(target.material)
	if err != nil {
		return nil, err
	}
	base, ok := client.Transport.(*http.Transport)
	if !ok {
		return nil, ErrAgentUnavailable
	}
	// A fresh HTTP/1 connection prevents net/http from retrying a POST on a
	// stale idle connection, even if the request body has not been sent yet.
	transport := base.Clone()
	if leaf != nil {
		if transport.TLSClientConfig == nil || transport.TLSClientConfig.InsecureSkipVerify {
			return nil, ErrAgentUnavailable
		}
		// Normal CA and hostname checks still run. Do not send a request to
		// another valid certificate for the same address.
		previous := transport.TLSClientConfig.VerifyConnection
		transport.TLSClientConfig.VerifyConnection = func(s tls.ConnectionState) error {
			if len(s.VerifiedChains) == 0 || len(s.PeerCertificates) == 0 || s.PeerCertificates[0].IsCA || sha256.Sum256(s.PeerCertificates[0].Raw) != *leaf {
				return ErrAgentUnconfirmed
			}
			if previous != nil {
				return previous(s)
			}
			return nil
		}
	}
	transport.DisableKeepAlives = true
	var protocols http.Protocols
	protocols.SetHTTP1(true)
	transport.Protocols = &protocols
	one := &http.Client{Transport: transport, CheckRedirect: client.CheckRedirect, Timeout: client.Timeout}
	endpoint := url.URL{Scheme: "https", Host: target.host, Path: path}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint.String(), bytes.NewReader(raw))
	if err != nil {
		return nil, ErrAgentUnavailable
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := one.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, fmt.Errorf("reconcile AWG device lease: %w", ctx.Err())
		}
		return nil, ErrAgentUnconfirmed
	}
	return resp, nil
}

// FetchPortCleanup asks only for a fresh readback. Never resend an install
// or a revoke after losing a receipt.
func (t *UserTransport) FetchPortCleanup(ctx context.Context, node, generation, installation, reservation uuid.UUID, withdrawal int64, scope, leaf [32]byte) (PortCleanupProof, LeaseTargetCheck, error) {
	var none PortCleanupProof
	if node == uuid.Nil || generation == uuid.Nil || installation == uuid.Nil || reservation == uuid.Nil || (withdrawal != 3 && withdrawal != 4) || scope == [32]byte{} || leaf == [32]byte{} {
		return none, nil, ErrAgentUnconfirmed
	}
	nonce, err := uuid.NewRandom()
	if err != nil {
		return none, nil, ErrAgentUnconfirmed
	}
	raw, err := json.Marshal(portCleanupQuery{installation, node, generation, reservation, withdrawal, hex.EncodeToString(scope[:]), nonce})
	if err != nil {
		return none, nil, ErrAgentUnconfirmed
	}
	ctx, cancel := context.WithTimeout(ctx, userAgentTimeout)
	defer cancel()
	target, err := t.leaseTarget(ctx, node)
	if err != nil {
		return none, nil, err
	}
	resp, err := t.postAWG(ctx, target, portCleanupPath, raw, &leaf)
	if err != nil {
		return none, nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode == http.StatusConflict && withdrawal == 3 && resp.Header.Get("Content-Type") == "application/json" {
		data, e := io.ReadAll(io.LimitReader(resp.Body, 513))
		var hint portPreparedReply
		if e == nil && len(data) <= 512 && json.Unmarshal(data, &hint) == nil && ctx.Err() == nil {
			val, e := hex.DecodeString(hint.Prepared)
			want, _ := json.Marshal(portPreparedReply{fmt.Sprintf("%x", sha256.Sum256(raw)), hex.EncodeToString(val)})
			if e == nil && len(val) == 32 && [32]byte(val) != [32]byte{} && bytes.Equal(want, data) {
				return PortCleanupProof{Intent: [32]byte(val)}, verifyPortTarget(node, target), ErrPortPrepared
			}
		}
	}
	if resp.StatusCode != http.StatusOK {
		return none, nil, ErrAgentUnconfirmed
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxUserAckBytes+1))
	var reply portCleanupReply
	if err != nil || len(body) > maxUserAckBytes || ctx.Err() != nil || json.Unmarshal(body, &reply) != nil || !reply.OK ||
		reply.Attempt == uuid.Nil || reply.Digest != fmt.Sprintf("%x", sha256.Sum256(raw)) {
		return none, nil, ErrAgentUnconfirmed
	}
	canonical, err := json.Marshal(reply)
	intent, e := hex.DecodeString(reply.Intent)
	if err != nil || !bytes.Equal(body, canonical) || e != nil || len(intent) != 32 || [32]byte(intent) == [32]byte{} || hex.EncodeToString(intent) != reply.Intent {
		return none, nil, ErrAgentUnconfirmed
	}
	sum := sha256.Sum256(append(intent, reply.Attempt[:]...))
	if reply.Record != hex.EncodeToString(sum[:]) {
		return none, nil, ErrAgentUnconfirmed
	}
	return PortCleanupProof{[32]byte(intent), sum, reply.Attempt}, verifyPortTarget(node, target), nil
}

// CheckPortPermit confirms the installed kernel permit at one instant.
// This neither authorizes a dispatch nor verifies external reachability.
func (t *UserTransport) CheckPortPermit(ctx context.Context, node, generation, installation, reservation uuid.UUID, scope, intent, leaf [32]byte) (LeaseTargetCheck, error) {
	if node == uuid.Nil || generation == uuid.Nil || installation == uuid.Nil || reservation == uuid.Nil || scope == [32]byte{} || intent == [32]byte{} || leaf == [32]byte{} {
		return nil, ErrAgentUnconfirmed
	}
	nonce, err := uuid.NewRandom()
	if err != nil {
		return nil, ErrAgentUnconfirmed
	}
	raw, err := json.Marshal(portPermitQuery{installation, node, generation, reservation, hex.EncodeToString(scope[:]), hex.EncodeToString(intent[:]), nonce})
	if err != nil {
		return nil, ErrAgentUnconfirmed
	}
	ctx, cancel := context.WithTimeout(ctx, userAgentTimeout)
	defer cancel()
	target, err := t.leaseTarget(ctx, node)
	if err != nil {
		return nil, err
	}
	resp, err := t.postAWG(ctx, target, portPermitPath, raw, &leaf)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, ErrAgentUnconfirmed
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxUserAckBytes+1))

	expected, e := json.Marshal(portPermitReply{true, fmt.Sprintf("%x", sha256.Sum256(raw))})
	if err != nil || e != nil || !bytes.Equal(body, expected) || ctx.Err() != nil {
		return nil, ErrAgentUnconfirmed
	}
	return verifyPortTarget(node, target), nil
}

// WithdrawPort is one idempotent attempt against the original pinned exit.
// The ACK never grants permission to free a slot. FetchPortCleanup independently
// verifies the detailed receipt and the target again at commit.
func (t *UserTransport) WithdrawPort(ctx context.Context, node, generation, installation, reservation uuid.UUID, withdrawal int64, scope, intent, leaf [32]byte) error {
	if withdrawal != 3 && withdrawal != 4 || node == uuid.Nil || generation == uuid.Nil || installation == uuid.Nil || reservation == uuid.Nil || scope == [32]byte{} || intent == [32]byte{} || leaf == [32]byte{} {
		return ErrAgentUnconfirmed
	}
	nonce, err := uuid.NewRandom()
	if err != nil {
		return ErrAgentUnconfirmed
	}
	raw, err := json.Marshal(portWithdrawalQuery{portCleanupQuery{installation, node, generation, reservation, withdrawal, hex.EncodeToString(scope[:]), nonce}, hex.EncodeToString(intent[:])})
	if err != nil {
		return ErrAgentUnconfirmed
	}
	ctx, cancel := context.WithTimeout(ctx, userAgentTimeout)
	defer cancel()
	target, err := t.leaseTarget(ctx, node)
	if err != nil {
		return err
	}
	resp, err := t.postAWG(ctx, target, portWithdrawalPath, raw, &leaf)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return ErrAgentUnconfirmed
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxUserAckBytes+1))

	expected, e := json.Marshal(portWithdrawalReply{true, fmt.Sprintf("%x", sha256.Sum256(raw))})
	if err != nil || e != nil || !bytes.Equal(body, expected) || ctx.Err() != nil {
		return ErrAgentUnconfirmed
	}
	return nil
}

// The first line carries the normal mTLS command or receipt. After
// that a single pulse may be outstanding. No application data or keys
// are sent on the pulse channel. Never retry via an older agent route.
func (t *UserTransport) watchEntry(ctx, lifetime context.Context, node uuid.UUID, cmd reconcileUserCommand, entry reconcileEntryCommand, digest string) error {
	frame, err := json.Marshal(entry)
	if err != nil || len(frame) > 1<<20 {
		return errInvalidUserCommand
	}
	path := "/reconcileEntryUserWatchedProfiled"
	if cmd.Add.Credentials.AmneziaWGAllowedIP != "" || cmd.Add.Credentials.AmneziaWGAllowedIP3 != "" {
		path = "/v2" + path
	}
	stream, cancel := context.WithCancel(lifetime)
	stop := context.AfterFunc(ctx, cancel)
	timer := time.AfterFunc(userAgentTimeout, cancel)
	reader, writer := io.Pipe()
	// An older HTTP/1 peer may wait for EOF before returning a refusal.
	// Cancelling a request does not unblock an io.Pipe read on its own.
	context.AfterFunc(stream, func() {
		_ = writer.CloseWithError(stream.Err())
		_ = reader.CloseWithError(stream.Err())
	})
	attached := false
	defer func() {
		if !attached {
			stop()
			timer.Stop()
			cancel()
			_ = reader.Close()
			_ = writer.Close()
		}
	}()
	go func() {
		if _, e := writer.Write(append(frame, '\n')); e != nil {
			cancel()
		}
	}()
	resp, err := t.requestAgent(stream, node, http.MethodPost, path, reader)
	if err != nil {
		return ErrAgentUnconfirmed
	}
	defer func() {
		if !attached {
			cancel()
			_ = resp.Body.Close()
		}
	}()
	if resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusMethodNotAllowed || resp.StatusCode == http.StatusNotImplemented {
		if strings.HasPrefix(path, "/v2/") {
			return ErrAgentAWGUnsupported
		}
		return ErrAgentUnsupported
	}
	if resp.StatusCode == http.StatusConflict || resp.StatusCode == http.StatusServiceUnavailable {
		_ = writer.Close()
		data, e := io.ReadAll(io.LimitReader(resp.Body, maxUserAckBytes+1))
		if e == nil && len(data) <= maxUserAckBytes {
			fields, valid := agentFields(data, false, "error")
			if valid && resp.StatusCode == http.StatusConflict && agentString(fields["error"]) == "ENTRY_STATE_CONFLICT" {
				return ErrAgentEntryStateConflict
			}
			if valid && resp.StatusCode == http.StatusServiceUnavailable && agentString(fields["error"]) == "AWG_CHECK_UNAVAILABLE" {
				return ErrAgentAWGCheckUnavailable
			}
		}
	}
	if resp.StatusCode != http.StatusOK || !profileReceipt(path, resp.Header) {
		return ErrAgentUnconfirmed
	}
	markers := resp.Header.Values("X-IceSlab-AWG-Check")
	if len(markers) != 1 || markers[0] != "1" {
		return ErrAgentUnconfirmed
	}
	b := bufio.NewReaderSize(resp.Body, maxUserAckBytes+1)
	line, e := b.ReadSlice('\n')
	if e != nil || len(line) > maxUserAckBytes || !userAcknowledged(line, cmd, digest) {
		return ErrAgentUnconfirmed
	}
	pulse := func() bool {
		if _, err := writer.Write([]byte{'.'}); err != nil {
			return false
		}
		v, err := b.ReadByte()
		return err == nil && v == '.'
	}
	if !pulse() || !timer.Stop() || !stop() || stream.Err() != nil {
		return ErrAgentUnconfirmed
	}
	attached = true
	go func() {
		defer cancel()
		defer func() { _ = resp.Body.Close() }()
		defer func() { _ = writer.Close() }()
		defer func() { _ = reader.Close() }()
		tick := time.NewTicker(time.Second)
		defer tick.Stop()
		for {
			select {
			case <-stream.Done():
				return
			case <-tick.C:
			}
			limit := time.AfterFunc(5*time.Second, cancel)
			ok := pulse()
			if !limit.Stop() || !ok {
				return
			}
		}
	}()
	return nil
}
