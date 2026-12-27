// Package ipchecks contains the side-effect-free contract for declarative IP
// checks. It validates executor evidence; it never executes user code or
// performs network, DNS, process, or filesystem operations.
package ipchecks

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/netip"
	"slices"
	"sort"
	"strings"
	"time"
	"unicode"
)

const SchemaVersion = 1

type Status string

const (
	StatusPass    Status = "pass"
	StatusFail    Status = "fail"
	StatusUnknown Status = "unknown"
	StatusStale   Status = "stale"
)

type ReasonCode string

const (
	ReasonPass                ReasonCode = "pass"
	ReasonFailed              ReasonCode = "failed"
	ReasonExpired             ReasonCode = "expired"
	ReasonTimeout             ReasonCode = "timeout"
	ReasonCAPTCHA             ReasonCode = "captcha"
	ReasonInvalidResponse     ReasonCode = "invalid_response"
	ReasonObserverUnavailable ReasonCode = "observer_unavailable"
	ReasonPositiveControl     ReasonCode = "positive_control_failed"
	ReasonVersionChanged      ReasonCode = "version_changed"
	ReasonDigestChanged       ReasonCode = "digest_changed"
	ReasonParametersChanged   ReasonCode = "parameters_changed"
	ReasonRouteMismatch       ReasonCode = "route_mismatch"
	ReasonDNSRouteMismatch    ReasonCode = "dns_route_mismatch"
	ReasonSourceIPMismatch    ReasonCode = "source_ip_mismatch"
	ReasonPublicIPMismatch    ReasonCode = "nat_changed"
	ReasonSpoofedEvidence     ReasonCode = "spoofed_evidence"
	ReasonInvalidTiming       ReasonCode = "invalid_timing"
	ReasonMissingEvidence     ReasonCode = "missing_evidence"
)

type ParameterKind string

const (
	ParameterString ParameterKind = "string"
	ParameterBool   ParameterKind = "bool"
	ParameterNumber ParameterKind = "number"
	ParameterSet    ParameterKind = "set"
)

// Parameter is deliberately a closed value type. There is no command,
// source-code, template, or interpreter field in the v1 declaration.
type Parameter struct {
	Name   string        `json:"name"`
	Kind   ParameterKind `json:"kind"`
	String string        `json:"string,omitempty"`
	Bool   bool          `json:"bool,omitempty"`
	Number float64       `json:"number,omitempty"`
	Set    []string      `json:"set,omitempty"`
}

// Definition is the immutable semantic input to one check version.
type Definition struct {
	Schema           int           `json:"schema"`
	Check            string        `json:"check"`
	Version          int64         `json:"version"`
	Mode             string        `json:"mode"`
	NodeID           string        `json:"nodeId"`
	AddressID        string        `json:"addressId"`
	SourceIP         string        `json:"sourceIp"`
	ExpectedPublicIP string        `json:"expectedPublicIp"`
	RouteID          string        `json:"routeId"`
	DNSRouteID       string        `json:"dnsRouteId"`
	Timeout          time.Duration `json:"timeout"`
	TTL              time.Duration `json:"ttl"`
	Params           []Parameter   `json:"params"`
}

type CheckRef struct {
	Check     string `json:"check"`
	NodeID    string `json:"nodeId"`
	AddressID string `json:"addressId"`
	Version   int64  `json:"version"`
	Digest    string `json:"digest"`
}

type VersionedDefinition struct {
	Definition
	Digest string `json:"digest"`
}

func NewVersionedDefinition(def Definition) (VersionedDefinition, error) {
	if err := def.Validate(); err != nil {
		return VersionedDefinition{}, err
	}
	digest, err := def.Digest()
	if err != nil {
		return VersionedDefinition{}, err
	}
	return VersionedDefinition{Definition: def, Digest: digest}, nil
}

func (d VersionedDefinition) Ref() CheckRef {
	return CheckRef{Check: d.Check, NodeID: d.NodeID, AddressID: d.AddressID, Version: d.Version, Digest: d.Digest}
}

func (d VersionedDefinition) Validate() error {
	if err := d.Definition.Validate(); err != nil {
		return err
	}
	digest, err := d.Definition.Digest()
	if err != nil {
		return err
	}
	if d.Digest == "" || d.Digest != digest {
		return ErrDefinitionDigest
	}
	return nil
}

func (d Definition) Validate() error {
	if d.Schema != SchemaVersion || d.Version <= 0 || !validToken(d.Check) || !validToken(d.Mode) ||
		!validToken(d.NodeID) || !validToken(d.AddressID) || !validToken(d.RouteID) || !validToken(d.DNSRouteID) ||
		d.Timeout <= 0 || d.TTL <= 0 {
		return ErrInvalidDefinition
	}
	if d.Mode != "egress" && d.Mode != "ingress" && d.Mode != "path" {
		return ErrInvalidDefinition
	}
	if !validIP(d.SourceIP) || d.ExpectedPublicIP != "" && !publicEvidenceIP(d.ExpectedPublicIP) {
		return ErrInvalidDefinition
	}
	seen := make(map[string]struct{}, len(d.Params))
	for _, parameter := range d.Params {
		if err := parameter.validate(); err != nil {
			return err
		}
		if _, exists := seen[parameter.Name]; exists {
			return ErrInvalidDefinition
		}
		seen[parameter.Name] = struct{}{}
	}
	return nil
}

func (d Definition) Digest() (string, error) {
	if err := d.Validate(); err != nil {
		return "", err
	}
	params := slices.Clone(d.Params)
	sort.Slice(params, func(i, j int) bool { return params[i].Name < params[j].Name })
	canonical := struct {
		Schema           int         `json:"schema"`
		Check            string      `json:"check"`
		Version          int64       `json:"version"`
		Mode             string      `json:"mode"`
		NodeID           string      `json:"nodeId"`
		AddressID        string      `json:"addressId"`
		SourceIP         string      `json:"sourceIp"`
		ExpectedPublicIP string      `json:"expectedPublicIp"`
		RouteID          string      `json:"routeId"`
		DNSRouteID       string      `json:"dnsRouteId"`
		TimeoutNanos     int64       `json:"timeoutNanos"`
		TTLNanos         int64       `json:"ttlNanos"`
		Params           []Parameter `json:"params"`
	}{d.Schema, d.Check, d.Version, d.Mode, d.NodeID, d.AddressID, d.SourceIP, d.ExpectedPublicIP, d.RouteID, d.DNSRouteID, d.Timeout.Nanoseconds(), d.TTL.Nanoseconds(), params}
	b, err := json.Marshal(canonical)
	if err != nil {
		return "", fmt.Errorf("marshal ip check definition: %w", err)
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:]), nil
}

func (d VersionedDefinition) Match(ref CheckRef) ReasonCode {
	switch {
	case ref.Check != d.Check || ref.NodeID != d.NodeID || ref.AddressID != d.AddressID:
		return ReasonParametersChanged
	case ref.Version != d.Version:
		return ReasonVersionChanged
	case ref.Digest != d.Digest:
		return ReasonDigestChanged
	default:
		return ""
	}
}

type PathProof struct {
	ObserverID       string
	RouteID          string
	SourceIP         string
	DNSRouteID       string
	DNSName          string
	ResolvedIPs      []string
	ObservedPublicIP string
	ObservedAt       time.Time
}

// SourceSnapshot is obtained by a trusted server-side rechecker after the
// runner reports. It is not accepted from an HTTP request body.
type SourceSnapshot struct {
	ExpectationVersion string
	Ref                CheckRef
	NodeID             string
	AddressID          string
	SourceIP           string
	PublicIP           string
	RouteID            string
	DNSRouteID         string
	Generation         string
	Revision           string
	ObservedAt         time.Time
}

type PositiveControl struct {
	Status           Status
	ObserverID       string
	RouteID          string
	SourceIP         string
	DNSRouteID       string
	ObservedPublicIP string
	CheckedAt        time.Time
}

// ObserverEvidence is supplied by the trusted runner separately from the
// declarative script result. Script output cannot assert route, DNS, or IP.
type ObserverEvidence struct {
	// Captured by the trusted observer before the run, never from script JSON.
	Inventory  InventoryFence
	RunID      string
	Ref        CheckRef
	Path       PathProof
	Control    PositiveControl
	ObservedAt time.Time
}

type ScriptResult struct {
	RunID      string
	Ref        CheckRef
	Status     Status
	Reason     ReasonCode
	Value      string
	StartedAt  time.Time
	FinishedAt time.Time
}

type Run struct {
	Definition VersionedDefinition
	Result     ScriptResult
	Evidence   ObserverEvidence
	Now        time.Time
}

type Assessment struct {
	RunID            string
	Ref              CheckRef
	Status           Status
	Reason           ReasonCode
	Value            string
	ObserverID       string
	RouteID          string
	SourceIP         string
	ObservedPublicIP string
	ObservedAt       time.Time
	ExpiresAt        time.Time
}

type Requirement struct {
	Ref       CheckRef
	Mandatory bool
	MaxAge    time.Duration
}

type AssignmentCandidate struct {
	ID       string
	Existing bool
}

var (
	ErrInvalidDefinition = errors.New("invalid ip check definition")
	ErrDefinitionDigest  = errors.New("ip check definition digest mismatch")
	ErrInvalidEvidence   = errors.New("invalid ip check evidence")
)

func (p Parameter) validate() error {
	if !validToken(p.Name) {
		return ErrInvalidDefinition
	}
	switch p.Kind {
	case ParameterString:
		if strings.IndexFunc(p.String, unicode.IsControl) >= 0 {
			return ErrInvalidDefinition
		}
	case ParameterBool:
	case ParameterNumber:
		if math.IsNaN(p.Number) || math.IsInf(p.Number, 0) {
			return ErrInvalidDefinition
		}
	case ParameterSet:
		if len(p.Set) == 0 {
			return ErrInvalidDefinition
		}
		values := slices.Clone(p.Set)
		sort.Strings(values)
		if !slices.Equal(values, p.Set) {
			return ErrInvalidDefinition
		}
		for i, value := range values {
			if value == "" || strings.IndexFunc(value, unicode.IsControl) >= 0 || i > 0 && value == values[i-1] {
				return ErrInvalidDefinition
			}
		}
	default:
		return ErrInvalidDefinition
	}
	return nil
}

func validToken(value string) bool {
	return value != "" && len(value) <= 256 && strings.IndexFunc(value, func(r rune) bool { return unicode.IsControl(r) || unicode.IsSpace(r) }) < 0
}

func validIP(value string) bool {
	address, err := netip.ParseAddr(value)
	return err == nil && address.String() == value && !address.Is4In6() && address.Zone() == "" &&
		!address.IsUnspecified() && !address.IsLoopback() && !address.IsMulticast() && !address.IsLinkLocalUnicast()
}
