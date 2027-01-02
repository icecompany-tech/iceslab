package parity_test

import (
	"context"
	"encoding/json"
	"net/url"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	subscribers "github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/contract"
	wire "github.com/icecompany-tech/iceslab/packages/contract"
	"github.com/jackc/pgx/v5"
)

// This synthetic node has two inbound IDs. A single allowed endpoint
// must never be interpreted as permission to use the other port on it.
func dedicatedWireScope(raw string, user uuid.UUID, both bool) bool {
	return vlessWireScope(raw, user, "127.0.0.1:24444", "127.0.0.1:24443", both)
}

func vlessWireScope(raw string, user uuid.UUID, ordinary, personal string, both bool) bool {
	want := map[string]bool{ordinary: true}
	if both {
		want[personal] = true
	}
	for _, line := range strings.Split(strings.TrimSpace(raw), "\n") {
		u, err := url.Parse(strings.TrimSpace(line))
		if err != nil || u.Scheme != "vless" || u.User == nil || u.User.String() != user.String() || !want[u.Host] || u.Path != "" {
			return false
		}
		q, err := url.ParseQuery(u.RawQuery)
		if err != nil || len(q) != 3 || !slices.Equal(q["type"], []string{"raw"}) || !slices.Equal(q["security"], []string{"none"}) || !slices.Equal(q["encryption"], []string{"none"}) {
			return false
		}
		delete(want, u.Host)
	}
	return len(want) == 0
}

func dedicatedReplayStages() []string {
	return []string{"initial", "reserved", "expired", "withdrawing", "released", "resold"}
}

type dedicatedReplay struct {
	stages []u2Stage
	tokens [2]string
}

func (r *dedicatedReplay) capture(t *testing.T, f productAccessOperator, x productAccessFixture, name string) {
	t.Helper()
	people := [2]uuid.UUID{x.userA, x.userB}
	index := len(r.stages)
	stages := dedicatedReplayStages()
	if index >= len(stages) || name != stages[index] {
		t.Fatal("unexpected dedicated replay stage")
	}
	// A subscriber must see the narrower scope on their existing URL.
	// Check this before updating any fixture token or user timestamp.
	if index > 0 {
		for i, user := range people {
			awaitRawSubscription(t, f, r.tokens[i], func(raw string) bool {
				return dedicatedWireScope(raw, user, false)
			})
		}
	}
	// A cached copy from the previous stage cannot contain these URLs.
	(hostSelectionFixture{users: people}).refreshSubscriptionTokens(t, f)
	stage := u2Stage{Name: name}
	for i, user := range people {
		var token string
		if err := f.pool.QueryRow(f.ctx, "SELECT subscription_token FROM users WHERE id=$1", user).Scan(&token); err != nil || token == "" {
			t.Fatal("read synthetic subscription marker")
		}
		if token == r.tokens[i] {
			t.Fatal("dedicated subscription marker did not rotate")
		}
		r.tokens[i] = token
		stage.Raw[i] = awaitRawSubscription(t, f, token, func(raw string) bool {
			return dedicatedWireScope(raw, user, i == 0 && index == 0)
		})
	}
	if os.Getenv("ICESLAB_DEDICATED_HANDOFF") != "" {
		tx, err := f.pool.BeginTx(f.ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
		if err != nil {
			t.Fatal("begin dedicated membership snapshot")
		}
		defer func() { _ = tx.Rollback(context.Background()) }()
		now := time.Now().UTC()
		for _, user := range people {
			desired, err := subscribers.DesiredNodeMembership(f.ctx, tx, user, x.node, now)
			if err != nil || desired == nil || desired.NodeID != x.node || desired.Action != subscribers.MembershipAdd || desired.Add == nil ||
				desired.Add.InboundIDs == nil || desired.Add.UserID != user.String() || desired.Add.Credentials.XrayUUID != user.String() {
				t.Fatal("missing explicit dedicated membership command")
			}
			add := *desired.Add
			add.Credentials = wire.ProtocolCredentials{XrayUUID: user.String()}
			stage.Commands = append(stage.Commands, u2Command{Node: 0, UserID: user, Revision: int64(index + 1), Add: &add})
		}
	}
	r.stages = append(r.stages, stage)
}

func (r *dedicatedReplay) finish(t *testing.T, x productAccessFixture) {
	t.Helper()
	if len(r.stages) != len(dedicatedReplayStages()) {
		t.Fatal("incomplete dedicated scope replay")
	}
	path := os.Getenv("ICESLAB_DEDICATED_HANDOFF")
	if path == "" {
		return
	}
	bindings := []map[string]any{
		{"id": x.bindingA, "node": 0, "address": "127.0.0.1", "port": x.portA},
		{"id": x.bindingB, "node": 0, "address": "127.0.0.1", "port": x.portB},
	}
	data, err := json.Marshal(map[string]any{"version": 1, "bindings": bindings, "users": [2]uuid.UUID{x.userA, x.userB}, "stages": r.stages})
	if err != nil || saveU2Selection(path, data) != nil {
		t.Fatal("write private dedicated scope handoff")
	}
}

func TestDedicatedWireScope(t *testing.T) {
	id := uuid.New()
	line := "vless://" + id.String() + "@127.0.0.1:24444?type=raw&security=none&encryption=none#B"
	first := strings.Replace(line, "24444", "24443", 1)
	if !dedicatedWireScope(line, id, false) || !dedicatedWireScope(line+"\n"+first, id, true) {
		t.Fatal("rejected the two authorized publication shapes")
	}
	for _, wrong := range []string{"", first, line + "\n" + line, first + "\n" + line, strings.Replace(line, id.String(), uuid.NewString(), 1),
		strings.Replace(line, "127.0.0.1", "127.0.0.2", 1), strings.Replace(line, "?type=raw", "?type=ws", 1),
		strings.Replace(line, "none#", "none&security=tls#", 1), strings.Replace(line, "none#", "none&leaseId=extra#", 1)} {
		if dedicatedWireScope(wrong, id, false) {
			t.Fatal("accepted an unintended dedicated subscription route")
		}
	}
}
