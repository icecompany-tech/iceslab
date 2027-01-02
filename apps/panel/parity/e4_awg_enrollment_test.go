package parity_test

import (
	"bytes"
	"context"
	"errors"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	fleet "github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/contract"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/awgdevices"
)

// Keep the live endpoint stable and change only the other binding.
func checkSiblingLeaseProbe(t *testing.T, f productAccessOperator, target awgdevices.Target, profile, sibling, otherProfile uuid.UUID, transport *fleet.UserTransport) {
	t.Helper()
	store := awgdevices.NewStore(f.pool)
	calls := 0
	probe := func(ctx context.Context, n, p, b uuid.UUID, d string) (fleet.LeaseTargetCheck, error) {
		calls++
		check, err := transport.CheckAWGDeviceLease(ctx, n, p, b, d)
		if err != nil {
			t.Fatal("first input probe failed")
		}
		f.exec("UPDATE profile_node_bindings SET port=51823 WHERE id=$1", sibling)
		return check, nil
	}
	reject := func() {
		t.Helper()
		if !errors.Is(store.EnableDeviceLeases(f.ctx, target, profile, false, probe), awgdevices.ErrInvalid) || calls != 0 {
			t.Fatal("invalid dual layout reached the agent")
		}
	}
	f.exec("UPDATE profiles SET awg_protocol=1 WHERE id=$1", otherProfile)
	reject()
	f.exec("UPDATE profiles SET awg_protocol=3,config=jsonb_set(config,'{subnet}',to_jsonb('10.66.66.128/25'::text)) WHERE id=$1", otherProfile)
	reject()
	f.exec("UPDATE profiles SET config=jsonb_set(config,'{subnet}',to_jsonb('10.77.77.0/24'::text)) WHERE id=$1", otherProfile)
	if !errors.Is(store.EnableDeviceLeases(f.ctx, target, profile, false, probe), awgdevices.ErrConflict) || calls != 1 {
		t.Fatal("sibling drift escaped the second enrollment check")
	}
	f.exec("UPDATE profile_node_bindings SET port=51821 WHERE id=$1", sibling)
	var count int
	if f.pool.QueryRow(f.ctx, "SELECT count(*) FROM panel.awg_node_protocols").Scan(&count) != nil || count != 0 {
		t.Fatal("failed probe pinned a protocol")
	}
}

// Only use the adjacent CLI in the private loopback scheduler stand.
func checkLeaseEnrollmentCLI(t *testing.T, f productAccessOperator, target awgdevices.Target, profile uuid.UUID, v3 bool) {
	t.Helper()
	links, err := net.Interfaces()
	exe, exeErr := os.Executable()
	if err != nil || len(links) != 1 || links[0].Flags&net.FlagLoopback == 0 || links[0].Flags&net.FlagUp == 0 ||
		exeErr != nil || filepath.Base(exe) != "panel.test" {
		t.Fatal("lease command requires private scheduler pair")
	}
	dir := filepath.Dir(exe)
	node, prof, binding := target.NodeID.String(), profile.String(), target.BindingID.String()
	call := func(action, gen, envBinding, confirm string, success bool) {
		t.Helper()
		ctx, cancel := context.WithTimeout(f.ctx, 7*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, filepath.Join(dir, "iceslab"), "awg-device-leases", action, node, prof, confirm)
		cmd.Env = []string{
			"PGUSER=" + os.Getenv("PGUSER"), "PGPASSWORD=" + os.Getenv("PGPASSWORD"),
			"ICESLAB_STAND_DATABASE_URL=" + os.Getenv("ICESLAB_PRODUCT_ACCESS_TEST_DATABASE_URL"),
			"ICESLAB_AWG_OWNER_NODE_ID=" + node, "ICESLAB_AWG_OWNER_PROFILE_ID=" + prof,
			"ICESLAB_AWG_OWNER_BINDING_ID=" + envBinding, "ICESLAB_AWG_OWNER_GENERATION=" + gen,
			"ICESLAB_AWG_OWNER_HOST=192.0.2.45", "ICESLAB_AWG_OWNER_LISTEN=127.0.0.2:3445",
			"ICESLAB_AWG_OWNER_CLIENT_SHA256=" + strings.Repeat("ab", 32),
			"ICESLAB_AWG_OWNER_CERT_FILE=" + filepath.Join(dir, "owner.crt"),
			"ICESLAB_AWG_OWNER_KEY_FILE=" + filepath.Join(dir, "owner.key"),
			"ICESLAB_AWG_OWNER_CLIENT_CA_FILE=" + filepath.Join(dir, "client-ca.crt"),
		}
		out, err := cmd.Output()
		if ctx.Err() != nil || success && (err != nil || !bytes.Equal(out, []byte("AWG v3 binding enrolled\n"))) ||
			!success && (err == nil || cmd.ProcessState == nil || cmd.ProcessState.ExitCode() != 1 || len(out) != 0) {
			t.Fatalf("lease CLI %s, want success=%t", action, success)
		}
	}
	assertRows := func(want int) {
		t.Helper()
		var modes, correct, deliveries int
		if f.pool.QueryRow(f.ctx, `SELECT count(*),count(*) FILTER (WHERE leased AND binding_id=$1 AND node_id=$2 AND profile_id=$3),
     (SELECT count(*) FROM panel.awg_deliveries) FROM panel.awg_binding_modes WHERE binding_id=$1`, target.BindingID, target.NodeID, profile).Scan(&modes, &correct, &deliveries) != nil ||
			modes != want || correct != want || deliveries != 0 {
			t.Fatal("lease mode count, identity or early grant")
		}
	}
	gen, wrong := "1", "3"
	if v3 {
		gen, wrong = wrong, gen
	}
	foreign := uuid.NewString()
	assertRows(0)
	call("verify", gen, binding, binding, false)
	call("enable", gen, binding, foreign, false)
	call("enable", gen, foreign, foreign, false)
	call("enable", wrong, binding, binding, false)
	var port int
	if f.pool.QueryRow(f.ctx, "SELECT port FROM profile_node_bindings WHERE id=$1", target.BindingID).Scan(&port) != nil {
		t.Fatal("missing enrollment port")
	}
	f.exec("UPDATE profile_node_bindings SET port=51822 WHERE id=$1", target.BindingID)
	call("enable", gen, binding, binding, false)
	f.exec("UPDATE profile_node_bindings SET port=$2 WHERE id=$1", target.BindingID, port)
	assertRows(0)
	call("enable", gen, binding, binding, true)
	assertRows(1)
	call("verify", gen, binding, binding, true)
	call("enable", gen, binding, binding, true)
	call("verify", wrong, binding, binding, false)
	assertRows(1)
}
