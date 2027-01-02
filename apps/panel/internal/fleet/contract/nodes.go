// Package contract is what Fleet gives the contexts above it (codex, rule 13): the
// stable part, it only grows (rule 21).
package contract

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/google/uuid"
)

// Nodes answers the questions about nodes the contexts above may ask.
type Nodes struct{ store *store }

var (
	ErrCoreInstallNodeNotFound = errors.New("core install node not found")
	ErrCoreInstallNodeDisabled = errors.New("core install node disabled")
	ErrCoreInstallNodeChanged  = errors.New("core install node changed")
)

// CoreInstallTarget is the locked node identity used while creating an
// installation ticket. The caller must perform network readiness checks before
// opening its write transaction and then lock/recheck this target immediately
// before inserting the ticket.
type CoreInstallTarget struct {
	ID      uuid.UUID
	Name    string
	Address string
	Status  string
}

// Names gives the name of each node asked about, deleted ones too: a cascade still
// names the hop it stood on.
func (n *Nodes) Names(ctx context.Context, ids []uuid.UUID) (map[uuid.UUID]string, error) {
	return n.store.names(ctx, ids, true)
}

// UndeletedNames supplies display names for node references in the Users API.
func (n *Nodes) UndeletedNames(ctx context.Context, ids []uuid.UUID) (map[uuid.UUID]string, error) {
	return n.store.names(ctx, ids, false)
}

// Facts are what a node said about itself. Engines is nil when the panel does not
// know: never reported, or a core without its engine, which makes the list unable
// to say no (node-engines.ts:63-73). An engine not installed is not run.
type Facts struct {
	Deleted bool
	Engines []string
}

// Facts gives the facts of each node asked about.
func (n *Nodes) Facts(ctx context.Context, ids []uuid.UUID) (map[uuid.UUID]Facts, error) {
	return n.store.facts(ctx, ids)
}

// engines reads nodes.cores, {observedAt, cores: [{name, engine?, installed?}]}.
func engines(raw []byte) []string {
	var v struct {
		Cores []struct {
			Engine    *string `json:"engine"`
			Installed *bool   `json:"installed"`
		} `json:"cores"`
	}
	if len(raw) == 0 || json.Unmarshal(raw, &v) != nil || v.Cores == nil {
		return nil
	}
	out := []string{}
	for _, c := range v.Cores {
		if c.Engine == nil {
			return nil
		}
		if c.Installed != nil && !*c.Installed {
			continue
		}
		if !contains(out, *c.Engine) {
			out = append(out, *c.Engine)
		}
	}
	return out
}

func contains(list []string, v string) bool {
	for _, x := range list {
		if x == v {
			return true
		}
	}
	return false
}

// LinkStamps gives when the part of each node's link a client holds last changed:
// the address and the self-steal name (hosts.freshness.ts:60-64).
func (n *Nodes) LinkStamps(ctx context.Context, ids []uuid.UUID) (map[uuid.UUID]time.Time, error) {
	return n.store.linkStamps(ctx, ids)
}

// ReportedEngines are the engines of a stored cores report, nil when the panel does
// not know (reportedEngines, node-engines.ts).
func ReportedEngines(cores []byte) []string { return engines(cores) }
