package contract

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"time"

	"github.com/google/uuid"
	wire "github.com/icecompany-tech/iceslab/packages/contract"
)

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

func (t *UserTransport) leaseTarget(ctx context.Context, nodeID uuid.UUID) (*inboundAgentTarget, error) {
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
	return target, nil
}

// LeaseTargetCheck rechecks the endpoint and trust material in the final
// database snapshot. The mTLS exchange never holds a database connection.
type LeaseTargetCheck func(context.Context, *Nodes) error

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
