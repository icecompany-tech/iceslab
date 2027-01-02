package parity_test

import (
	"context"
	"crypto/x509"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/membership"
	wire "github.com/icecompany-tech/iceslab/packages/contract"
)

// Only the remote agents are simulated. Hold one reply while the other
// nodes finish their River jobs. Never infer an ACK from an HTTP request.
type regionalHold struct {
	node          uuid.UUID
	removing      bool
	seen, release chan struct{}
}
type regionalAgents struct {
	hold    atomic.Pointer[regionalHold]
	rosters atomic.Int32
	control atomic.Uint32
	tunnels [3]atomic.Int32
}

// All four fixture agents listen on 127.0.0.1. The UDP port comes from
// the leg, never the agent's HTTPS address. Reject a second destination
// even if the expected line is also present.
func regionalPeer(leg wire.ChainTunnel, peer string, port int, dial bool) bool {
	if port <= 0 || port > 65535 || (dial && leg.ListenPort != 0) || (!dial && leg.ListenPort != port) {
		return false
	}
	var peers, keys, targets, listens int
	for _, line := range strings.Split(leg.Conf, "\n") {
		name, value, ok := strings.Cut(strings.TrimSpace(line), "=")
		name = strings.ToLower(strings.TrimSpace(name))
		value = strings.TrimSpace(value)
		switch name {
		case "[peer]":
			peers++
		case "publickey":
			keys++
			if !ok || peers != 1 || value != peer {
				return false
			}
		case "endpoint":
			targets++
			if !ok || !dial || peers != 1 || value != "127.0.0.1:"+strconv.Itoa(port) {
				return false
			}
		case "listenport":
			listens++
			if !ok || dial || peers != 0 || value != strconv.Itoa(port) {
				return false
			}
		}
	}
	return peers == 1 && keys == 1 && ((dial && targets == 1 && listens == 0) || (!dial && targets == 0 && listens == 1))
}

// Compare each leg against the intended exit and the current committed
// peer identity. A count alone would accept a stale A in place of B.
func (agents *regionalAgents) correctLegs(ctx context.Context, f productAccessOperator, entry, a, b, node uuid.UUID, chain *wire.NodeChain) bool {
	exits := []uuid.UUID{a, b}
	if h := agents.hold.Load(); h != nil && h.removing {
		exits = []uuid.UUID{b}
	}
	if node != entry {
		if !slices.Contains(exits, node) {
			return chain == nil
		}
		exits = []uuid.UUID{node}
	}
	if chain == nil || len(chain.Tunnels) != len(exits) {
		return false
	}
	seen := map[string]bool{}
	for _, exit := range exits {
		var index, port int
		var from, to string
		if f.pool.QueryRow(ctx, `SELECT "index",port,config->'from'->>'publicKey',config->'to'->>'publicKey'
FROM cascade_tunnels WHERE from_node_id=$1 AND to_node_id=$2`, entry, exit).Scan(&index, &port, &from, &to) != nil || from == "" || to == "" || from == to {
			return false
		}
		iface := "awg-l" + strconv.Itoa(index)
		if seen[iface] {
			return false
		}
		seen[iface] = true
		peer := from
		if node == entry {
			peer = to
		}
		if !slices.ContainsFunc(chain.Tunnels, func(leg wire.ChainTunnel) bool {
			if leg.Iface != iface || !regionalPeer(leg, peer, port, node == entry) {
				return false
			}
			if node == entry {
				for _, bad := range []string{"127.0.0.2:" + strconv.Itoa(port), "127.0.0.1:" + strconv.Itoa(port%65535+1)} {
					altered := leg
					altered.Conf = strings.Replace(leg.Conf, "127.0.0.1:"+strconv.Itoa(port), bad, 1)
					if regionalPeer(altered, peer, port, true) {
						return false
					}
				}
			}
			return true
		}) {
			return false
		}
	}
	return true
}

func (agents *regionalAgents) start(t *testing.T, f productAccessOperator, x productAccessFixture, region, a, b, other uuid.UUID) func() {
	t.Helper()
	ctx, stop := context.WithCancel(f.ctx)
	ca, signer, caPEM, _ := jobCert(t, nil, nil, 41, 0)
	_, _, cert, key := jobCert(t, ca, signer, 42, x509.ExtKeyUsageServerAuth)
	_, _, client, clientKey := jobCert(t, ca, signer, 43, x509.ExtKeyUsageClientAuth)
	f.exec("INSERT INTO keygen_ca(id,cert_pem,private_key_pem,panel_client_cert_pem,panel_client_key_pem) VALUES(1,$1,'fixture',$2,$3)", string(caPEM), string(client), string(clientKey))
	f.cleanup(func() { f.exec("DELETE FROM keygen_ca WHERE id=1 AND cert_pem=$1", string(caPEM)) })
	for i, node := range []uuid.UUID{x.node, a, b, other} {
		srv := jobAgent(t, ca, cert, key, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			enc := json.NewEncoder(w)
			if r.TLS == nil || len(r.TLS.VerifiedChains) == 0 {
				t.Error("regional mTLS missing")
				w.WriteHeader(403)
				return
			}
			switch r.URL.Path {
			case "/entryRosterEpoch":
				_ = enc.Encode(map[string]any{"owned": false, "epoch": strings.Repeat("a", 64)})
			case "/applyInbounds":
				var req wire.ApplyInboundsRequest
				if json.NewDecoder(r.Body).Decode(&req) != nil || (i == 0 && (len(req.Inbounds) != 1 || req.Inbounds[0].ID != x.bindingA.String())) || ((i == 1 || i == 2) && len(req.Inbounds) != 0) || (i == 3 && (len(req.Inbounds) != 1 || req.Inbounds[0].ID != x.bindingB.String() || req.Chain != nil)) {
					t.Errorf("regional inbound mismatch node %d count %d", i, len(req.Inbounds))
					w.WriteHeader(409)
					return
				}
				if i == 3 {
					_ = enc.Encode(map[string]any{"ok": true, "applied": len(req.Inbounds), "skipped": 0})
					return
				}
				if !agents.correctLegs(ctx, f, x.node, a, b, node, req.Chain) {
					t.Errorf("regional tunnel mismatch node %d", i)
					w.WriteHeader(409)
					return
				}
				var count int
				if req.Chain != nil {
					count = len(req.Chain.Tunnels)
				}
				agents.tunnels[i].Store(int32(count))
				if h := agents.hold.Load(); h != nil && node == h.node {
					select {
					case h.seen <- struct{}{}:
					default:
					}
					select {
					case <-h.release:
					case <-ctx.Done():
						return
					case <-r.Context().Done():
						if ctx.Err() == nil {
							t.Error("agent request timed out before release")
						}
						return
					}
				}
				_ = enc.Encode(map[string]any{"ok": true, "applied": len(req.Inbounds), "skipped": 0})
			case "/reconcileUser":
				var cmd struct {
					UserID   uuid.UUID            `json:"userId"`
					Revision int64                `json:"revision"`
					Add      *wire.AddUserRequest `json:"add"`
				}
				valid := json.NewDecoder(r.Body).Decode(&cmd) == nil && cmd.Revision > 0 && (cmd.UserID == x.userA || cmd.UserID == x.userB)
				if add := cmd.Add; add != nil {
					valid = valid && add.UserID == cmd.UserID.String() && add.InboundIDs != nil && len(*add.InboundIDs) == 1
					if valid {
						binding := (*add.InboundIDs)[0]
						valid = (i == 0 && cmd.UserID == x.userA && binding == x.bindingA.String()) || (i == 3 && binding == x.bindingB.String())
					}
				}
				if !valid {
					t.Error("unexpected regional membership")
					w.WriteHeader(409)
					return
				}
				if i == 3 && cmd.Add != nil {
					if cmd.UserID == x.userA {
						agents.control.Or(1)
					} else {
						agents.control.Or(2)
					}
				}
				w.Header().Set("X-IceSlab-AWG-Check", "1")
				_ = enc.Encode(map[string]any{"userId": cmd.UserID, "revision": cmd.Revision, "ok": true})
			case "/addUsers":
				var req wire.AddUsersRequest
				if (i != 0 && i != 3) || json.NewDecoder(r.Body).Decode(&req) != nil {
					t.Error("unexpected regional roster")
					w.WriteHeader(409)
					return
				}
				var results []map[string]any
				found := false
				for _, u := range req.Users {
					if u.InboundIDs == nil {
						t.Error("implicit regional scope")
						w.WriteHeader(409)
						return
					}
					ids := *u.InboundIDs
					valid := false
					if i == 3 {
						valid = (u.UserID == x.userA.String() || u.UserID == x.userB.String()) && (len(ids) == 0 || (len(ids) == 1 && ids[0] == x.bindingB.String()))
					} else {
						valid = u.UserID == x.userB.String() && len(ids) == 0
						if u.UserID == x.userA.String() && !found {
							found = true
							valid = len(ids) == 1 && ids[0] == x.bindingA.String()
						}
					}
					if !valid {
						t.Errorf("regional user scope mismatch count=%d", len(ids))
						w.WriteHeader(409)
						return
					}
					results = append(results, map[string]any{"userId": u.UserID, "ok": true})
				}
				if i == 0 && !found {
					t.Error("missing regional user")
				}
				if i == 0 {
					agents.rosters.Add(1)
				}
				_ = enc.Encode(map[string]any{"results": results})
			default:
				t.Error("unexpected regional agent request")
				w.WriteHeader(404)
			}
		})
		f.cleanup(srv.Close)
		if i == 0 || i == 3 {
			f.exec("UPDATE nodes SET address=$1 WHERE id=$2", srv.Listener.Addr().String(), node)
		} else {
			f.exec("INSERT INTO nodes(id,name,address,heartbeat_secret,updated_at,status,region_id,country_code) VALUES($1,$2,$3,'fixture',now(),'online',$4,'NL')", node, node.String(), srv.Listener.Addr().String(), region)
		}
	}
	done := make(chan error, 1)
	go func() { done <- membership.Run(ctx, f.pool, slog.New(slog.NewTextHandler(io.Discard, nil))) }()
	return func() {
		stop()
		select {
		case err := <-done:
			if err != nil {
				t.Error("regional worker failed")
			}
		case <-time.After(16 * time.Second):
			t.Error("regional worker shutdown timeout")
		}
	}
}
