package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"regexp"
	"sort"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/contract"
	journal "github.com/icecompany-tech/iceslab/apps/panel/internal/journal/contract"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
	subscribers "github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/contract"
	viewsessions "github.com/icecompany-tech/iceslab/apps/panel/internal/views/sessions"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

type sessionAgent interface {
	LiveSessions(context.Context, uuid.UUID) (contract.LiveSessions, error)
	RestartSession(context.Context, uuid.UUID, contract.RestartSessionInput) (contract.RestartSessionResult, error)
}
type sessionService struct {
	p        Parts
	pool     *pgxpool.Pool
	agent    sessionAgent
	presence interface {
		Lingering(context.Context, []uuid.UUID) (map[uuid.UUID]contract.Lingering, error)
	}
}
type sessionNode struct {
	id           uuid.UUID
	name, status string
}
type sessionLiveResult struct {
	snap contract.LiveSessions
	err  error
}

func pollSessionNodes(ctx context.Context, nodes []sessionNode, agent sessionAgent) []sessionLiveResult {
	results := make([]sessionLiveResult, len(nodes))
	jobs := make(chan int)
	workers := 8
	if len(nodes) < workers {
		workers = len(nodes)
	}
	var wg sync.WaitGroup
	for worker := 0; worker < workers; worker++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range jobs {
				if nodes[i].status == "disabled" {
					continue
				}
				if ctx.Err() != nil {
					results[i].err = ctx.Err()
					continue
				}
				if agent == nil {
					results[i].err = contract.ErrAgentUnavailable
					continue
				}
				results[i].snap, results[i].err = agent.LiveSessions(ctx, nodes[i].id)
			}
		}()
	}
	for i := range nodes {
		if nodes[i].status != "disabled" {
			select {
			case jobs <- i:
			case <-ctx.Done():
				results[i].err = ctx.Err()
			}
		}
	}
	close(jobs)
	wg.Wait()
	return results
}

var sessionTimeRE = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(?:\.\d+)?Z$`)

func newSessionService(p Parts, pool *pgxpool.Pool, agent sessionAgent) *sessionService {
	return &sessionService{p: p, pool: pool, agent: agent, presence: contract.NewPresence(pool, p.Redis)}
}

func (s *sessionService) List(ctx context.Context) (any, error) {
	rows, err := s.pool.Query(ctx, `SELECT id,name,status FROM nodes WHERE deleted_at IS NULL ORDER BY name`)
	if err != nil {
		return nil, fmt.Errorf("list session nodes: %w", err)
	}
	nodes := []sessionNode{}
	for rows.Next() {
		var n sessionNode
		if err := rows.Scan(&n.id, &n.name, &n.status); err != nil {
			rows.Close()
			return nil, fmt.Errorf("scan session node: %w", err)
		}
		nodes = append(nodes, n)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, fmt.Errorf("iterate session nodes: %w", err)
	}
	rows.Close()
	out := map[string]any{"rows": []any{}, "coverage": []any{}}
	results := pollSessionNodes(ctx, nodes, s.agent)
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("list live sessions: %w", err)
	}
	for i, n := range nodes {
		if err := ctx.Err(); err != nil {
			return nil, fmt.Errorf("list live sessions: %w", err)
		}
		if n.status == "disabled" {
			out["coverage"] = append(out["coverage"].([]any), map[string]any{"nodeId": n.id, "nodeName": n.name, "state": "unavailable"})
			continue
		}
		snap, e := results[i].snap, results[i].err
		if e != nil {
			var he contract.SessionHTTPError
			if errors.As(e, &he) && he.Status == http.StatusNotFound && s.presence != nil {
				if old, pe := s.presence.Lingering(ctx, []uuid.UUID{n.id}); pe == nil {
					if err := ctx.Err(); err != nil {
						return nil, fmt.Errorf("list lingering sessions: %w", err)
					}
					names := make([]string, 0, len(old[n.id].Users))
					for _, u := range old[n.id].Users {
						names = append(names, u.Email)
					}
					people, pe := subscribers.NewPeople(s.pool).ByXrayNames(ctx, names)
					if pe != nil {
						out["coverage"] = append(out["coverage"].([]any), map[string]any{"nodeId": n.id, "nodeName": n.name, "state": "unavailable"})
						continue
					}
					for _, l := range old[n.id].Users {
						out["rows"] = append(out["rows"].([]any), legacySessionRow(n.id, n.name, l.Email, old[n.id].ObservedAt, people))
					}
					out["coverage"] = append(out["coverage"].([]any), map[string]any{"nodeId": n.id, "nodeName": n.name, "state": "legacy"})
					continue
				}
			}
			out["coverage"] = append(out["coverage"].([]any), map[string]any{"nodeId": n.id, "nodeName": n.name, "state": "unavailable"})
			continue
		}
		state := "partial"
		if snap.Complete {
			state = "live"
		}
		valid := len(snap.Rows) <= 100000 && len(snap.Streams) <= 100000 && (snap.Ticket == "" || viewsessions.ValidTicket(snap.Ticket))
		for _, src := range snap.Sources {
			if src != "xray" && src != "hysteria" {
				valid = false
			}
		}
		local := []any{}
		var people map[string]subscribers.Person
		observedAt := time.Now().UTC().Format("2006-01-02T15:04:05.000Z")
		if valid {
			names := make([]string, 0, len(snap.Rows)+len(snap.Streams))
			for _, raw := range snap.Rows {
				var v struct {
					Email string `json:"email"`
				}
				_ = json.Unmarshal(raw, &v)
				names = append(names, v.Email)
			}
			for _, raw := range snap.Streams {
				var v struct {
					UserID string `json:"userId"`
				}
				_ = json.Unmarshal(raw, &v)
				names = append(names, v.UserID)
			}
			people, e = subscribers.NewPeople(s.pool).ByXrayNames(ctx, names)
			if err := ctx.Err(); err != nil {
				return nil, fmt.Errorf("list session people: %w", err)
			}
			if e != nil {
				valid = false
			}
			for _, raw := range snap.Rows {
				if !valid {
					break
				}
				row, ok := sessionRow(raw, false)
				if !ok {
					valid = false
					break
				}
				decorateSessionRow(row, false, snap.Ticket, observedAt)
				row["nodeId"] = n.id
				row["nodeName"] = n.name
				applySessionPerson(row, people)
				local = append(local, row)
			}
		}
		if valid {
			for _, raw := range snap.Streams {
				if !valid {
					break
				}
				row, ok := sessionRow(raw, true)
				if !ok {
					valid = false
					break
				}
				decorateSessionRow(row, true, "", observedAt)
				row["nodeId"] = n.id
				row["nodeName"] = n.name
				applySessionPerson(row, people)
				local = append(local, row)
			}
		}
		if !valid {
			state = "unavailable"
		} else {
			out["rows"] = append(out["rows"].([]any), local...)
		}
		sources := snap.Sources
		if sources == nil {
			sources = []string{"xray"}
		}
		coverage := map[string]any{"nodeId": n.id, "nodeName": n.name, "state": state}
		if state != "unavailable" {
			coverage["sources"] = sources
		}
		out["coverage"] = append(out["coverage"].([]any), coverage)
	}
	resultRows := out["rows"].([]any)
	sort.SliceStable(resultRows, func(i, j int) bool {
		a, b := resultRows[i].(map[string]any), resultRows[j].(map[string]any)
		str := func(v any) string {
			if v == nil {
				return ""
			}
			s, _ := v.(string)
			return s
		}
		if x, y := str(a["nodeName"]), str(b["nodeName"]); x != y {
			return x < y
		}
		if x, y := str(a["username"]), str(b["username"]); x != y {
			return x < y
		}
		return str(a["address"]) < str(b["address"])
	})
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("sort live sessions: %w", err)
	}
	return out, nil
}

func legacySessionRow(nodeID uuid.UUID, nodeName, name, observedAt string, people map[string]subscribers.Person) map[string]any {
	row := map[string]any{"userId": nil, "username": nil, "email": nil, "address": nil, "lastSeen": nil, "removed": true, "ticket": nil, "nodeId": nodeID, "nodeName": nodeName, "observedAt": observedAt}
	if p, ok := people[name]; ok {
		row["userId"], row["username"] = p.ID, p.Username
	}
	return row
}

func decorateSessionRow(row map[string]any, stream bool, ticket, observedAt string) {
	row["engine"] = "hysteria"
	row["ticket"] = nil
	if stream {
		row["email"], row["address"] = nil, nil
		row["lastSeen"] = row["lastActiveAt"]
		delete(row, "lastActiveAt")
	} else {
		row["engine"] = "xray"
		row["ticket"] = nil
		if ticket != "" {
			row["ticket"] = ticket
		}
		if seconds, ok := row["lastSeen"].(float64); ok {
			row["lastSeen"] = time.Unix(int64(seconds), 0).UTC().Format("2006-01-02T15:04:05.000Z")
		}
	}
	row["observedAt"] = observedAt
}

func applySessionPerson(row map[string]any, people map[string]subscribers.Person) {
	var key string
	if email, ok := row["email"].(string); ok {
		key = email
	}
	if key == "" {
		if uid, ok := row["userId"].(string); ok {
			key = uid
		}
	}
	if p, ok := people[key]; ok {
		row["userId"], row["username"] = p.ID, p.Username
	} else {
		row["userId"], row["username"] = nil, nil
	}
}

func sessionRow(raw json.RawMessage, stream bool) (map[string]any, bool) {
	var in map[string]any
	if json.Unmarshal(raw, &in) != nil || in == nil {
		return nil, false
	}
	out := map[string]any{}
	if stream {
		uid, uok := in["userId"].(string)
		st, sok := in["startedAt"].(string)
		la, lok := in["lastActiveAt"].(string)
		by, bok := in["bytes"].(string)
		rm, rok := in["removed"].(bool)
		if !uok || !sok || !lok || !bok || !rok || uid == "" || st == "" || la == "" || by == "" {
			return nil, false
		}
		if utf8.RuneCountInString(uid) > 128 || !decimalBytes(by) || !validSessionTime(st) || !validSessionTime(la) {
			return nil, false
		}
		out["userId"], out["startedAt"], out["lastActiveAt"], out["bytes"], out["removed"] = uid, st, la, by, rm
	} else {
		em, eok := in["email"].(string)
		ad, aok := in["address"].(string)
		ls, lok := in["lastSeen"].(float64)
		rm, rok := in["removed"].(bool)
		if !eok || !aok || !lok || !rok || em == "" || utf8.RuneCountInString(em) > 128 || net.ParseIP(ad) == nil || ls < 0 || ls > 253402300799 || ls != float64(int64(ls)) {
			return nil, false
		}
		out["email"], out["address"], out["lastSeen"], out["removed"] = em, ad, ls, rm
	}
	return out, true
}

func decimalBytes(s string) bool {
	if len(s) == 0 || len(s) > 20 {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

func validSessionTime(s string) bool {
	return sessionTimeRE.MatchString(s) && func() bool {
		_, err := time.Parse(time.RFC3339Nano, s)
		return err == nil
	}()
}

func (s *sessionService) Restart(ctx context.Context, id uuid.UUID, in viewsessions.RestartInput) (viewsessions.RestartResult, error) {
	var name, status string
	err := s.pool.QueryRow(ctx, "SELECT name,status FROM nodes WHERE id=$1 AND deleted_at IS NULL", id).Scan(&name, &status)
	if errors.Is(err, pgx.ErrNoRows) {
		return viewsessions.RestartResult{}, fmt.Errorf("restart session: %w", kernel.Refuse("NODE_NOT_FOUND", "Node not found"))
	}
	if err != nil {
		return viewsessions.RestartResult{}, fmt.Errorf("read session node: %w", err)
	}
	actor, err := operatorAuditActor(ctx)
	if err != nil {
		return viewsessions.RestartResult{}, fmt.Errorf("resolve session restart actor: %w", err)
	}

	// Record the actual result, not just the attempt. Never include a ticket,
	// email or address. An audit outage cannot undo a completed remote restart.
	result, restartErr := s.restartOnAgent(ctx, id, status, in)
	entry := journal.Entry{Action: "node.sessions.restart", Actor: actor, Target: journal.Party{Kind: "node", ID: &id, Label: name}, Outcome: "ok"}
	if restartErr != nil {
		entry.Outcome = "failed"
		var refusal *kernel.Refusal
		if errors.As(restartErr, &refusal) && refusal.Code != "RESTART_UNCONFIRMED" {
			entry.Outcome = "refused"
			entry.Refusal = refusal.Code
		}
	}
	auditCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
	defer cancel()
	if err := journal.NewWriter(s.pool, s.p.Redis, kernel.SystemClock{}, s.p.Logger).Record(auditCtx, entry); err != nil {
		s.p.Logger.Error("session restart audit write failed")
	}
	return result, restartErr
}

func (s *sessionService) restartOnAgent(ctx context.Context, id uuid.UUID, status string, in viewsessions.RestartInput) (viewsessions.RestartResult, error) {
	if status == "disabled" {
		return viewsessions.RestartResult{}, fmt.Errorf("restart session: %w", kernel.Refuse("NODE_DISABLED", "Node disabled"))
	}
	if s.agent == nil {
		return viewsessions.RestartResult{}, fmt.Errorf("restart session: %w", kernel.Refuse("RESTART_UNCONFIRMED", "Restart unconfirmed"))
	}
	r, err := s.agent.RestartSession(ctx, id, contract.RestartSessionInput{Engine: in.Engine, Scope: in.Scope, Ticket: in.Ticket, Email: in.Email, Address: in.Address})
	if err != nil {
		var se contract.SessionHTTPError
		if errors.As(err, &se) {
			if se.Status == http.StatusConflict {
				return viewsessions.RestartResult{}, fmt.Errorf("restart session: %w", kernel.Refuse("STALE_SESSION", "Session is stale"))
			}
			if se.Status == http.StatusNotFound {
				return viewsessions.RestartResult{}, fmt.Errorf("restart session: %w", kernel.Refuse("UPDATE_AGENT", "Update agent"))
			}
		}
		return viewsessions.RestartResult{}, fmt.Errorf("restart session: %w", kernel.Refuse("RESTART_UNCONFIRMED", "Restart unconfirmed"))
	}
	if !r.Restarted {
		return viewsessions.RestartResult{}, fmt.Errorf("restart session: %w", kernel.Refuse("RESTART_UNCONFIRMED", "Restart unconfirmed"))
	}
	return viewsessions.RestartResult{Restarted: true}, nil
}

var _ viewsessions.Snapshot = (*sessionService)(nil)
var _ viewsessions.Restarter = (*sessionService)(nil)
