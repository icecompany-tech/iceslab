package awgports

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"time"

	"github.com/google/uuid"
)

func (p ExitObservation) mappingDigest() [32]byte {
	r := p.Reservation
	return MappingDigest(r.Ref.ID, r.Ref.Version, r.DeviceID, r.LeaseID, r.LeaseVersion, r.LocalIP.String(), r.PeerIP.String(), r.Transport, r.First, r.Last, r.PeerFirst, p.LinkID, p.AttemptID, p.RouteRevision, p.PlanDigest, p.RouteUntil.Unix())
}

// Parse the same representation when pinning a disabled table and when
// inspecting it later. Traffic counters and remaining time are not identity.
func parseDNATState(body []byte, p ExitObservation, id uuid.UUID, live bool) (dnatState, error) {
	table := dnatTable(p)
	var out struct{ Nftables []map[string]map[string]any }
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	if err := dec.Decode(&out); err != nil {
		return dnatState{}, err
	}
	if dec.Decode(new(any)) != io.EOF {
		return dnatState{}, ErrPortCheckUncertain
	}
	var s dnatState
	var static []map[string]map[string]any
	for _, row := range out.Nftables {
		if len(row) != 1 {
			return s, ErrPortCheckUncertain
		}
		if row["metainfo"] != nil {
			continue
		}
		if obj := row["table"]; obj != nil && obj["family"] == "ip" && obj["name"] == table {
			if _, err := fmt.Sscan(fmt.Sprint(obj["handle"]), &s.Identity.Table); err != nil {
				return s, err
			}
		}
		if obj := row["set"]; obj != nil && obj["table"] == table && obj["name"] == permitSet(id) && obj["type"] == "iface_index" {
			if _, err := fmt.Sscan(fmt.Sprint(obj["handle"]), &s.Identity.Gate); err != nil {
				return s, err
			}
			if elems, ok := obj["elem"]; ok {
				values, ok := elems.([]any)
				if !ok || len(values) > 1 {
					return s, ErrPortCheckUncertain
				}
				if len(values) == 1 {
					item, _ := values[0].(map[string]any)
					e, _ := item["elem"].(map[string]any)
					v := fmt.Sprint(e["val"])
					if v != p.UplinkName && v != fmt.Sprint(p.Uplink) {
						return s, ErrPortCheckUncertain
					}
					if live {
						timeout, ok1 := e["timeout"].(json.Number)
						expires, ok2 := e["expires"].(json.Number)
						ttl, e1 := timeout.Int64()
						left, e2 := expires.Int64()
						// nft JSON reports whole seconds. The immutable wall
						// clock cutoff also applies to every permitted packet.
						if !ok1 || !ok2 || e1 != nil || e2 != nil || left < 1 || left > ttl || left > int64(time.Until(p.RouteUntil)/time.Second)+1 {
							return s, ErrPortCheckUncertain
						}
					}
					s.Permitted = true
				}
				delete(obj, "elem")
			}
		}
		if obj := row["chain"]; obj != nil && obj["table"] == table && obj["hook"] == nil {
			switch obj["name"] {
			case submissionChain(id):
				if s.Pending || obj["family"] != "ip" {
					return s, ErrPortCheckUncertain
				}
				s.Pending = true
				continue
			case "activated":
				if s.Activated {
					return s, ErrPortCheckUncertain
				}
				s.Activated = true
				continue
			case fmt.Sprintf("withdrawn_%x", id[:]):
				s.Withdrawn = true
				continue
			}
		}
		if obj := row["rule"]; obj != nil {
			expr, _ := obj["expr"].([]any)
			for _, e := range expr {
				v, _ := e.(map[string]any)
				if count, ok := v["counter"].(map[string]any); ok {
					delete(count, "packets")
					delete(count, "bytes")
				}
			}
		}
		static = append(static, row)
	}
	if s.Pending && (s.Activated || s.Permitted || s.Withdrawn) {
		return dnatState{}, ErrPortCheckUncertain
	}
	encoded, err := json.Marshal(static)
	s.Identity.Rules = sha256.Sum256(encoded)
	return s, err
}

// CheckPermit is a point-in-time kernel observation, never a grant or a
// cleanup receipt. Only single-reservation dispatches are supported.
func (s *ReceiptSource) CheckPermit(ctx context.Context, installation, reservation, generation uuid.UUID, scope, intent [32]byte) error {
	if s == nil || generation != s.generation || scope == [32]byte{} || intent == [32]byte{} {
		return ErrInvalidPortCheck
	}
	return s.withInstallation(ctx, installation, reservation, func(t CleanupTarget, list receiptList) (result error) {
		if len(t.Reservations) != 1 || t.Intent != intent {
			return ErrPortCheckUncertain
		}
		l, err := lockDNAT(t.Directory)
		if err != nil {
			return err
		}
		defer func() {
			if l.Close() != nil {
				result = ErrPortCheckUncertain
			}
		}()
		anchor := dnatAnchor{Scope: dnatScope{Installation: t.Installation, Node: t.Node, Generation: t.Generation, Boot: t.Boot, Namespace: t.Namespace, Reservations: t.Reservations}, Intent: intent}
		rows, err := l.load(anchor)
		if err != nil || len(rows) != 1 {
			return ErrPortCheckUncertain
		}
		row := rows[0]
		p := row.Proof
		if p.mappingDigest() != scope || p.Reservation.Ref != t.Reservations[0] {
			return ErrPortCheckUncertain
		}
		before, err := readDNATGeneration(ctx)
		if err != nil || before == 0 {
			return ErrPortCheckUncertain
		}
		for range 2 {
			if _, err := os.Lstat(filepath.Join(t.Directory, "cleanup")); !os.IsNotExist(err) {
				return ErrPortCheckUncertain
			}
			link, e := net.InterfaceByIndex(p.Uplink)
			if e != nil || link.Name != p.UplinkName || link.Flags&net.FlagUp == 0 {
				return ErrPortCheckUncertain
			}
			tun, e := net.InterfaceByIndex(p.TunnelIndex)
			if e != nil || tun.Flags&net.FlagUp == 0 {
				return ErrPortCheckUncertain
			}
			raw, e := list(ctx, dnatTable(p))
			if e != nil || !permitMatches(raw, row) {
				return ErrPortCheckUncertain
			}
		}
		if _, err = l.load(anchor); err != nil {
			return ErrPortCheckUncertain
		}
		after, err := readDNATGeneration(ctx)
		if err != nil || before != after || !p.valid(t.Reservations[0], time.Now()) {
			return ErrPortCheckUncertain
		}
		return ctx.Err()
	})
}

func permitMatches(raw []byte, row dnatIntent) bool {
	state, err := parseDNATState(raw, row.Proof, row.Instance, true)
	return err == nil && state.Identity == row.Kernel && state.Activated && state.Permitted && !state.Withdrawn
}
