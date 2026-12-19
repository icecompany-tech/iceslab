package chain

import (
	"context"
	"encoding/json"
	"fmt"
	"net/netip"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
)

// The exact source rule also carries kernel echo replies. A second rule
// terminates lookup before the main table even if GRE is down.
const greRuleProtocol = "186"

type grePolicyRule struct {
	Priority int             `json:"priority,omitempty"`
	Src      string          `json:"src,omitempty"`
	Dst      string          `json:"dst,omitempty"`
	Table    json.RawMessage `json:"table,omitempty"`
	Proto    json.RawMessage `json:"protocol,omitempty"`
	Action   json.RawMessage `json:"action,omitempty"`
	stray    bool
}

func (r *grePolicyRule) UnmarshalJSON(body []byte) error {
	type raw grePolicyRule
	var parsed raw
	if err := json.Unmarshal(body, &parsed); err != nil {
		return err
	}
	*r = grePolicyRule(parsed)
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(body, &fields); err != nil {
		return err
	}
	for key := range fields {
		switch key {
		case "priority", "src", "dst", "table", "protocol", "action":
		default:
			r.stray = true
		}
	}
	return nil
}

func greRuleValue(v json.RawMessage) string {
	return strings.Trim(string(v), "\"")
}

type grePolicies struct {
	lookup bool
	guard  bool
}

func (m *GREManager) rulePriority() int { return 16000 + 2*m.cfg.Slot }

type greEndpoints struct {
	Local, Peer netip.Addr
}

func (m *GREManager) policies(v greInventory, endpoint *greEndpoints) (grePolicies, error) {
	var result grePolicies
	pref := m.rulePriority()
	table := strconv.Itoa(m.table())
	for _, rule := range v.rules {
		ruleTable := greRuleValue(rule.Table)
		if rule.Priority != pref && rule.Priority != pref+1 && ruleTable != table {
			continue
		}
		src, hasSrc := greHost(rule.Src)
		dst, hasDst := greHost(rule.Dst)
		if endpoint == nil || greRuleValue(rule.Proto) != greRuleProtocol || rule.stray || !hasDst || dst != endpoint.Peer {
			return grePolicies{}, fmt.Errorf("%w: occupied GRE policy rule", ErrGREConflict)
		}
		action := greRuleValue(rule.Action)
		switch {
		case rule.Priority == pref && hasSrc && src == endpoint.Local && ruleTable == table &&
			(action == "" || action == "to_tbl" || action == "1") && !result.lookup:
			result.lookup = true
		case rule.Priority == pref+1 && (rule.Src == "" || rule.Src == "all") && (ruleTable == "" || ruleTable == "0") &&
			(action == "unreachable" || action == "7") && !result.guard:
			result.guard = true
		default:
			return grePolicies{}, fmt.Errorf("%w: unexpected GRE policy selector", ErrGREConflict)
		}
	}
	return result, nil
}

func (m *GREManager) policy(ctx context.Context, endpoint greEndpoints, operation string, guard bool) error {
	pref := m.rulePriority()
	args := []string{"-4", "rule", operation}
	if guard {
		pref++
	} else {
		args = append(args, "from", netip.PrefixFrom(endpoint.Local, 32).String())
	}
	args = append(args, "pref", strconv.Itoa(pref), "to", netip.PrefixFrom(endpoint.Peer, 32).String(), "protocol", greRuleProtocol)
	if guard {
		args = append(args, "type", "unreachable")
	} else {
		args = append(args, "lookup", strconv.Itoa(m.table()))
	}
	_, err := m.run(ctx, args...)
	return err
}

func (m *GREManager) ensurePolicies(ctx context.Context, state greState, policy grePolicies) error {
	// Install the terminal rule first. Neither unbound traffic nor a bound
	// socket may fall through to the main table for this peer address.
	if !policy.guard {
		if err := m.policy(ctx, *state.Policy, "add", true); err != nil {
			return err
		}
	}
	if !policy.lookup {
		return m.policy(ctx, *state.Policy, "add", false)
	}
	return nil
}

// ProbeBound verifies the exact local revision, then exercises the peer with
// a full-MTU IPv4/ICMP echo. Both the routing decision and ping are bound to
// the GRE device. This proves reachability, not peer identity or a data plane.
func (m *GREManager) ProbeBound(ctx context.Context, linkID uuid.UUID, revision uint64) (GREPath, error) {
	var result GREPath
	err := m.Verify(ctx, linkID, revision, func(ctx context.Context, path GREPath) error {
		ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		state, err := m.load()
		if err != nil {
			return err
		}
		var rules []grePolicyRule
		if err := m.inspect(ctx, &rules, "-j", "-N", "-4", "rule", "show"); err != nil {
			return err
		}
		policy, err := m.policies(greInventory{rules: rules}, state.Policy)
		if err != nil {
			return err
		}
		if !policy.guard || !policy.lookup {
			return fmt.Errorf("both GRE policy rules are required: %w", ErrGREUnverified)
		}
		lookup := []string{"-j", "-N", "-4", "route", "get", path.Peer.String(), "from", path.Local.String()}
		if err := m.checkProbeRoute(ctx, path, lookup); err != nil {
			return err
		}
		if err := m.checkProbeRoute(ctx, path, append(lookup, "oif", path.Interface)); err != nil {
			return err
		}
		if _, err := m.cfg.Run(ctx, m.cfg.PingBin, "-4", "-n", "-I", path.Interface, "-I", path.Local.String(),
			"-M", "do", "-s", strconv.Itoa(path.MTU-28), "-c", "1", "-W", "2", path.Peer.String()); err != nil {
			return fmt.Errorf("GRE echo: %w", err)
		}
		result = path
		return nil
	})
	return result, err
}

func (m *GREManager) checkProbeRoute(ctx context.Context, path GREPath, argv []string) error {
	var routes []greRoute
	if err := m.inspect(ctx, &routes, argv...); err != nil {
		return err
	}
	if len(routes) != 1 || routes[0].Dev != path.Interface || !routes[0].tableIs(strconv.Itoa(path.Table)) ||
		(routes[0].Src != "" && routes[0].Src != path.Local.String()) ||
		(routes[0].Type != "" && routes[0].Type != "unicast" && routes[0].Type != "1") {
		return fmt.Errorf("inner lookup did not select the GRE device and table")
	}
	return nil
}
