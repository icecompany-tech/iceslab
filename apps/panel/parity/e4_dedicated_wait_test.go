package parity_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/contract/addressinventory"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/exitrights"
	wire "github.com/icecompany-tech/iceslab/packages/contract"
)

// A lock held past the inventory deadline or the lease deadline must leave
// no claim. Observe the PostgreSQL wait rather than guessing when it starts.
func checkDedicatedWait(t *testing.T, f productAccessOperator, expireSnapshot bool) {
	t.Helper()
	ctx, cancel := context.WithTimeout(f.ctx, 6*time.Second)
	defer cancel()
	node := uuid.New()
	req := dedicatedInheritanceRequest(node, uuid.New(), time.Now().UTC())
	req.OperationKey = uuid.NewString()
	address, ip := "127.0.0.1:41105", "4.2.2.4"
	if !expireSnapshot {
		address, ip = "127.0.0.1:41106", "4.2.2.5"
	}
	f.exec(`INSERT INTO nodes(id,name,address,status,heartbeat_secret,updated_at)
VALUES($1,$2,$3,'online',decode('00','hex'),now())`, node, "wait-"+node.String(), address)
	f.cleanup(func() {
		f.exec("DELETE FROM panel.exit_leases WHERE operation_key=$1", req.OperationKey)
		f.exec("DELETE FROM panel.node_address_inventory WHERE node_id=$1", node)
		f.exec("DELETE FROM nodes WHERE id=$1", node)
	})
	inv := addressinventory.New(f.pool)
	ticket, err := inv.Begin(ctx, node)
	if err != nil || ticket <= 0 {
		t.Fatal("begin inventory", err)
	}
	// A disabled probe can have a JSON null observations field. The fleet
	// accepted such snapshots before the address guards were installed.
	old := wire.AddressSnapshot{Schema: 1, NodeID: node.String(), Generation: uuid.NewString(), Revision: "1",
		ObservedAt: time.Now().UTC().Add(-addressinventory.MaxAge + 100*time.Millisecond).Format(time.RFC3339Nano),
		Addresses: []wire.AddressObservation{{ID: exitrights.StableAddressID(node, "eth0", "10.77.0.19").String(),
			Interface: "eth0", LocalIP: "10.77.0.19", PrefixLength: 24, Up: true, Kind: "host", Observations: nil}}, Routes: []wire.AddressRoute{}}
	if saved, err := inv.Save(ctx, node, ticket, old, time.Now().UTC()); err != nil || !saved {
		t.Fatal("older snapshot without observations was not stored", err)
	}
	ticket, err = inv.Begin(ctx, node)
	if err != nil || ticket <= 0 {
		t.Fatal("begin replacement observation", err)
	}
	observed := time.Now().UTC()
	want := exitrights.ErrUnconfirmed
	if expireSnapshot {
		observed = observed.Add(-addressinventory.MaxAge + 1500*time.Millisecond)
	} else {
		req.TTL = 100 * time.Millisecond
		want = exitrights.ErrExpired
	}
	a := wire.AddressObservation{
		ID: exitrights.StableAddressID(node, "eth0", "10.77.0.19").String(), Interface: "eth0", LocalIP: "10.77.0.19", PrefixLength: 24, Kind: "host", Up: true,
		Observations: []wire.AddressProbe{{Observer: "first", PublicIP: ip, Status: "ok"}, {Observer: "second", PublicIP: ip, Status: "ok"}},
	}
	snap := wire.AddressSnapshot{Schema: 1, NodeID: node.String(), Generation: uuid.NewString(), Revision: "1", ObservedAt: observed.Format(time.RFC3339Nano), Addresses: []wire.AddressObservation{a}, Routes: []wire.AddressRoute{}}
	if saved, err := inv.Save(ctx, node, ticket, snap, time.Now().UTC()); err != nil || !saved {
		t.Fatal("save inventory", err)
	}
	seedDedicatedRetirement(t, f, node)
	holder, err := f.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holder.Rollback(f.ctx) }()
	if _, err = holder.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('iceslab.exit_lease.node.' || $1::text,0))`, node.String()); err != nil {
		t.Fatal(err)
	}
	result := make(chan error, 1)
	go func() {
		_, e := exitrights.NewStore(f.pool).ReserveDedicated(ctx, req)
		result <- e
	}()
	if !waitForHostSelectionBlock(ctx, f, int(holder.Conn().PgConn().PID())) {
		t.Fatal("no observed reservation wait")
	}
	if expireSnapshot {
		time.Sleep(time.Until(observed.Add(addressinventory.MaxAge)) + 10*time.Millisecond)
	} else {
		time.Sleep(req.TTL + 10*time.Millisecond)
	}
	if err = holder.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	select {
	case err = <-result:
		if !errors.Is(err, want) {
			t.Errorf("delayed reservation, snapshot expiry=%t: got %v, want %v", expireSnapshot, err, want)
		}
	case <-ctx.Done():
		t.Fatal("reservation did not finish")
	}
	var rows int
	if err := f.pool.QueryRow(f.ctx, `SELECT count(*) FROM panel.exit_leases WHERE operation_key=$1`, req.OperationKey).Scan(&rows); err != nil || rows != 0 {
		t.Errorf("delayed reservation persisted after expiry, rows=%d", rows)
	}
}
