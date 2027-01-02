package parity_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	subscribers "github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/contract"
	wire "github.com/icecompany-tech/iceslab/packages/contract"
	"github.com/jackc/pgx/v5"
)

func TestU2HandoffIsPrivateAndWriteOnce(t *testing.T) {
	if runtime.GOOS != "linux" {
		if saveU2Selection(filepath.Join(t.TempDir(), "selection.json"), []byte("bad")) == nil {
			t.Fatal("accepted a handoff outside Linux")
		}
		return
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "selection.json")
	if err := os.Chmod(dir, 0755); err != nil {
		t.Fatal("prepare permission probe")
	}
	if saveU2Selection(path, []byte("bad")) == nil {
		t.Fatal("accepted a shared directory")
	}
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal("prepare private directory")
	}
	if err := saveU2Selection(path, []byte("first")); err != nil {
		t.Fatal("cannot create private handoff")
	}
	if saveU2Selection(path, []byte("second")) == nil {
		t.Fatal("overwrote a previous handoff")
	}
	data, err := os.ReadFile(path)
	info, statErr := os.Stat(path)
	if err != nil || statErr != nil || info.Mode().Perm() != 0600 || string(data) != "first" {
		t.Fatal("incorrect handoff permissions or contents")
	}
}

// The optional Linux replay consumes only synthetic VLESS material from
// this fresh PG fixture. No tokens, admin cookie or panel credentials cross
// the boundary. Delivery revisions here describe the order of the replay.
type u2Command struct {
	Node     int                  `json:"node"`
	UserID   uuid.UUID            `json:"userId"`
	Revision int64                `json:"revision"`
	Add      *wire.AddUserRequest `json:"add,omitempty"`
}

type u2Stage struct {
	Name     string      `json:"name"`
	Raw      [2]string   `json:"raw"`
	Commands []u2Command `json:"commands"`
}

type u2Replay struct {
	stages []u2Stage
}

func (r *u2Replay) capture(t *testing.T, f productAccessOperator, x hostSelectionFixture, raw [2]string) {
	t.Helper()
	if os.Getenv("ICESLAB_U2_HANDOFF") == "" {
		return
	}
	names := [...]string{"wide", "narrow", "selected", "cleared"}
	stage := u2Stage{Name: names[len(r.stages)], Raw: raw}
	tx, err := f.pool.BeginTx(f.ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		t.Fatal("begin U2 replay snapshot")
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	now := time.Now().UTC()
	for node, id := range x.nodes {
		for _, user := range x.users {
			target, err := subscribers.DesiredNodeMembership(f.ctx, tx, user, id, now)
			if err != nil || target == nil || target.NodeID != id {
				t.Fatal("missing U2 membership command")
			}
			cmd := u2Command{Node: node, UserID: user, Revision: int64(len(r.stages) + 1)}
			switch target.Action {
			case subscribers.MembershipRemove:
				if target.Add != nil {
					t.Fatal("unexpected grant on removal")
				}
			case subscribers.MembershipAdd:
				if target.Add == nil || target.Add.InboundIDs == nil || len(*target.Add.InboundIDs) == 0 ||
					target.Add.UserID != user.String() || target.Add.Credentials.XrayUUID != user.String() {
					t.Fatal("missing explicit VLESS membership scope")
				}
				add := *target.Add
				add.Credentials = wire.ProtocolCredentials{XrayUUID: user.String()}
				cmd.Add = &add
			case subscribers.MembershipWaitFirstPush, subscribers.MembershipNeedsAWG, subscribers.MembershipNeedsCascadePush:
				t.Fatal("unconfirmed U2 membership")
			default:
				t.Fatal("unknown U2 membership action")
			}
			stage.Commands = append(stage.Commands, cmd)
		}
	}
	r.stages = append(r.stages, stage)
}

func (r *u2Replay) finish(t *testing.T, x hostSelectionFixture) {
	t.Helper()
	path := os.Getenv("ICESLAB_U2_HANDOFF")
	if path == "" {
		return
	}
	if len(r.stages) != 4 {
		t.Fatal("incomplete U2 replay")
	}
	var bindings []map[string]any
	for _, h := range x.hosts {
		node := slices.Index(x.nodes[:], h.node)
		bindings = append(bindings, map[string]any{"id": h.binding, "node": node, "address": h.address, "port": h.port})
	}
	data, err := json.Marshal(map[string]any{"version": 1, "bindings": bindings, "users": x.users, "stages": r.stages})
	if err != nil || saveU2Selection(path, data) != nil {
		t.Fatal("cannot save private U2 replay")
	}
}

func saveU2Selection(path string, data []byte) error {
	info, err := os.Lstat(filepath.Dir(path))
	if runtime.GOOS != "linux" || !filepath.IsAbs(path) || err != nil || !info.IsDir() || info.Mode().Perm() != 0700 {
		return errors.New("private Linux handoff directory required")
	}
	file, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return fmt.Errorf("create U2 replay: %w", err)
	}
	_, err = file.Write(data)
	if closeErr := file.Close(); err != nil || closeErr != nil {
		return errors.New("write U2 replay")
	}
	return nil
}
