package parity_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/app"
	wire "github.com/icecompany-tech/iceslab/packages/contract"
)

// In bridge mode, only the production transport can acknowledge a command.
// The in-memory recorder checks exactly the same sequence in either mode.
type recoveryAgent struct {
	e4PersonalDeliveryAgent
	remote app.PersonalSourceAgent
}

func (a *recoveryAgent) ReconcilePersonalSource(ctx context.Context, node uuid.UUID, command wire.PersonalSourceCommand) error {
	if a.remote != nil {
		if err := a.remote.ReconcilePersonalSource(ctx, node, command); err != nil {
			return err
		}
	}
	return a.e4PersonalDeliveryAgent.ReconcilePersonalSource(ctx, node, command)
}

func (a *recoveryAgent) RemoveUser(ctx context.Context, node uuid.UUID, user string, revision int64) error {
	if a.remote != nil {
		if err := a.remote.RemoveUser(ctx, node, user, revision); err != nil {
			return err
		}
	}
	return a.e4PersonalDeliveryAgent.RemoveUser(ctx, node, user, revision)
}

func recoveryRelay(t *testing.T, f productAccessOperator, x productAccessFixture) string {
	t.Helper()
	if os.Getenv("ICESLAB_E4_DEDICATED_RECOVERY") != "1" {
		return ""
	}
	dir := validateE4BridgeDir(t, os.Getenv("ICESLAB_E4_BRIDGE_DIR"))
	registerE4PersonalRelay(t, f, x, dir)
	return dir
}

func recoveryStep(t *testing.T, dir, send, ack string) {
	t.Helper()
	if dir == "" {
		return
	}
	writeE4BridgeMarker(t, filepath.Join(dir, send))
	waitE4BridgeMarker(t, filepath.Join(dir, ack))
}

func recoveryProfile(t *testing.T, dir, uri string) {
	t.Helper()
	if dir == "" {
		return
	}
	temp := filepath.Join(dir, "profile.tmp")
	writeE4BridgeFile(t, temp, uri)
	if err := os.Rename(temp, filepath.Join(dir, "client.uri")); err != nil {
		t.Fatal("publish synthetic profile")
	}
	waitE4BridgeMarker(t, filepath.Join(dir, "connected"))
}
