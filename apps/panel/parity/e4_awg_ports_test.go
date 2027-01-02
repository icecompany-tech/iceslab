package parity_test

import (
	"context"
	"errors"
	"net/http"
	"os"
	"strconv"
	"testing"
	"time"

	"github.com/google/uuid"
	panelapp "github.com/icecompany-tech/iceslab/apps/panel/internal/app"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/awgdevices"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/awgports"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

type awgPortSnapshot struct {
	Version int64
	Status  string
}

func awgPortPath(deviceID, reservationID uuid.UUID) string {
	return "/api/product-access/awg-devices/" + deviceID.String() + "/ports/" + reservationID.String()
}

func readAWGPortSnapshot(t *testing.T, body map[string]any) awgPortSnapshot {
	t.Helper()
	if len(body) != 2 {
		t.Fatalf("AWG port response leaked fields: %d", len(body))
	}
	if _, ok := body["version"]; !ok {
		t.Fatal("AWG port response has no version")
	}
	if _, ok := body["status"]; !ok {
		t.Fatal("AWG port response has no status")
	}
	return awgPortSnapshot{Version: mapInt64(body, "version"), Status: mapString(body, "status")}
}

func expectAWGPortStatus(t *testing.T, f productAccessOperator, session bool, method, path string, body any, origin string, want int) {
	t.Helper()
	status, _ := f.request(t, session, method, path, body, origin)
	if status != want {
		t.Fatalf("AWG port %s status %d want %d", method, status, want)
	}
}

func cloneAWGPortPayload(src map[string]any) map[string]any {
	dst := make(map[string]any, len(src))
	for key, value := range src {
		dst[key] = value
	}
	return dst
}

func expectAWGPortUniqueViolation(t *testing.T, f productAccessOperator, operation func(pgx.Tx) error) {
	t.Helper()
	tx, err := f.pool.BeginTx(f.ctx, pgx.TxOptions{})
	if err != nil {
		t.Fatal("begin AWG port uniqueness probe")
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	err = operation(tx)
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != "23505" || pgErr.ConstraintName != "awg_port_listener_conflict" {
		if err == nil {
			t.Fatal("AWG port uniqueness probe unexpectedly succeeded")
		}
		t.Fatal("missing dedicated AWG listener conflict")
	}
}

// The operator commits a reservation while this catalog writer is
// holding a pre-reservation snapshot. The database must fence the writer.
func reserveWithStaleAWGWriter(t *testing.T, f productAccessOperator, node uuid.UUID, path string, payload map[string]any) (int, map[string]any) {
	t.Helper()
	tx, err := f.pool.BeginTx(f.ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead})
	if err != nil {
		t.Fatal("start stale port writer")
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	var profile uuid.UUID
	if err := tx.QueryRow(f.ctx, "SELECT id FROM profiles WHERE NOT EXISTS (SELECT FROM profile_node_bindings b WHERE b.profile_id=profiles.id AND b.node_id=$1) ORDER BY id LIMIT 1", node).Scan(&profile); err != nil {
		t.Fatal("pin catalog snapshot")
	}
	status, body := f.request(t, true, http.MethodPut, path, payload, f.origin)
	if status != http.StatusOK {
		return status, body
	}
	_, err = tx.Exec(f.ctx, "INSERT INTO profile_node_bindings(profile_id,node_id,port,transport) VALUES($1,$2,24012,'tcp')", profile, node)
	var db *pgconn.PgError
	if !errors.As(err, &db) || db.Code != "40001" {
		t.Fatal("stale port writer was not fenced")
	}
	return status, body
}

// A valid reservation may outlive the exit's health. Simulate that loss
// in an uncommitted transaction and roll it back before the next probe.
func checkAWGPortExitLoss(t *testing.T, f productAccessOperator, device, id, exit uuid.UUID) {
	t.Helper()
	tx, err := f.pool.BeginTx(f.ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		t.Fatal("begin AWG preparation health check")
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	tag, err := tx.Exec(f.ctx, "UPDATE nodes SET status='offline' WHERE id=$1 AND status IN ('online','degraded')", exit)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatal("simulate loss of the reserved exit")
	}
	request, proof, err := panelapp.ResolveAWGPortPreparation(f.ctx, tx, device, id, 1)
	if err == nil || request != (awgports.Request{}) || proof != (awgports.Proof{}) {
		t.Fatal("offline exit retained AWG port preparation authority")
	}
	if _, err := tx.Exec(f.ctx, "SELECT 1"); err != nil {
		t.Fatal("AWG port preparation aborted the transaction instead of refusing an offline exit")
	}
}

func checkAWGPortHostConflicts(t *testing.T, f productAccessOperator, route panelapp.AWGPeerRoute) {
	t.Helper()
	var profileID uuid.UUID
	if err := f.pool.QueryRow(f.ctx, `
		SELECT p.id FROM profiles p
		WHERE NOT EXISTS (
			SELECT 1 FROM profile_node_bindings b
			WHERE b.profile_id=p.id AND b.node_id=$1
		)
		ORDER BY p.id LIMIT 1`, route.Exit.NodeID).Scan(&profileID); err != nil {
		t.Fatal("find an existing profile for AWG port uniqueness probes")
	}
	nodeID := route.Exit.NodeID
	insertTCP := func(tx pgx.Tx, id, profile uuid.UUID, port int, publicPort any) error {
		_, err := tx.Exec(f.ctx, `INSERT INTO profile_node_bindings(id,profile_id,node_id,port,public_port,transport) VALUES($1,$2,$3,$4,$5,'tcp')`, id, profile, nodeID, port, publicPort)
		return err
	}
	expectAWGPortUniqueViolation(t, f, func(tx pgx.Tx) error {
		return insertTCP(tx, uuid.New(), profileID, 24012, nil)
	})
	expectAWGPortUniqueViolation(t, f, func(tx pgx.Tx) error {
		return insertTCP(tx, uuid.New(), profileID, 24015, 24012)
	})
	expectAWGPortUniqueViolation(t, f, func(tx pgx.Tx) error {
		binding := uuid.New()
		if err := insertTCP(tx, binding, profileID, 24015, nil); err != nil {
			return err
		}
		_, err := tx.Exec(f.ctx, "UPDATE profile_node_bindings SET port=24012 WHERE id=$1", binding)
		return err
	})
	expectAWGPortUniqueViolation(t, f, func(tx pgx.Tx) error {
		binding := uuid.New()
		if err := insertTCP(tx, binding, profileID, 24015, nil); err != nil {
			return err
		}
		_, err := tx.Exec(f.ctx, "UPDATE profile_node_bindings SET public_port=24012 WHERE id=$1", binding)
		return err
	})
	expectAWGPortUniqueViolation(t, f, func(tx pgx.Tx) error {
		binding, host := uuid.New(), uuid.New()
		if err := insertTCP(tx, binding, profileID, 24015, nil); err != nil {
			return err
		}
		if _, err := tx.Exec(f.ctx, "INSERT INTO hosts(id,binding_id,remark,updated_at) VALUES($1,$2,'awg-port-probe',now())", host, binding); err != nil {
			return err
		}
		_, err := tx.Exec(f.ctx, "UPDATE hosts SET port_override=24012 WHERE id=$1", host)
		return err
	})

	tx, err := f.pool.BeginTx(f.ctx, pgx.TxOptions{})
	if err != nil {
		t.Fatal("begin UDP AWG port probe")
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	// The same external number is valid for UDP before the UDP reservation is
	// created below; this transaction is deliberately rolled back.
	if _, err := tx.Exec(f.ctx, `INSERT INTO profile_node_bindings(id,profile_id,node_id,port,transport) VALUES($1,$2,$3,24012,'udp')`, uuid.New(), profileID, nodeID); err != nil {
		t.Fatal("UDP port 24012 was rejected before UDP reservation")
	}
}

// Only the UDP reservation remains at this point. Direct SS2022
// listeners use both transports even though the binding stores TCP.
func checkAWGPortDualTransport(t *testing.T, f productAccessOperator, node, device uuid.UUID, udp map[string]any) {
	profile, binding := uuid.New(), uuid.New()
	f.exec("INSERT INTO profiles(id,name,protocol,config) VALUES($1,'port-fixture-ss','shadowsocks','{}')", profile)
	defer f.exec("DELETE FROM profiles WHERE id=$1", profile)
	const add = "INSERT INTO profile_node_bindings(id,profile_id,node_id,transport,port) VALUES($1,$2,$3,'tcp',$4)"
	expectAWGPortUniqueViolation(t, f, func(tx pgx.Tx) error {
		_, err := tx.Exec(f.ctx, add, binding, profile, node, 24012)
		return err
	})
	// A TCP-only binding is valid beside UDP, but switching the profile
	// to SS2022 must not acquire the reserved UDP socket.
	f.exec("UPDATE profiles SET protocol='xray' WHERE id=$1", profile)
	f.exec(add, binding, profile, node, 24012)
	defer f.exec("DELETE FROM profile_node_bindings WHERE id=$1", binding)
	expectAWGPortUniqueViolation(t, f, func(tx pgx.Tx) error {
		_, err := tx.Exec(f.ctx, "UPDATE profiles SET protocol='shadowsocks' WHERE id=$1", profile)
		return err
	})
	var intact bool
	if err := f.pool.QueryRow(f.ctx, "SELECT p.protocol='xray' AND b.port=24012 AND b.transport='tcp' FROM profiles p JOIN profile_node_bindings b ON p.id=b.profile_id WHERE p.id=$1 AND b.id=$2", profile, binding).Scan(&intact); err != nil || !intact {
		t.Fatal("failed protocol change altered listener")
	}
	f.exec("UPDATE profile_node_bindings SET port=24018 WHERE id=$1", binding)
	f.exec("UPDATE profiles SET protocol='shadowsocks' WHERE id=$1", profile)
	candidate := cloneAWGPortPayload(udp)
	candidate["firstPort"], candidate["lastPort"] = 24018, 24018
	path := awgPortPath(device, uuid.New())
	expectAWGPortStatus(t, f, true, http.MethodPut, path, candidate, f.origin, http.StatusConflict)
	expectAWGPortStatus(t, f, true, http.MethodGet, path, nil, f.origin, http.StatusNotFound)
}

func checkAWGPorts(t *testing.T, f productAccessOperator, d awgdevices.Device, route panelapp.AWGPeerRoute, foreign string) {
	// Start this independent operator scenario in a new minute of the
	// test Redis clock. Miniredis TTLs never advance automatically.
	// The real HTTP limiter remains active; never retry a rejected write.
	f.advanceCache(time.Minute + time.Second)
	routeRevision, err := strconv.ParseInt(route.Revision, 10, 64)
	if err != nil || routeRevision <= 0 {
		t.Fatal("AWG route revision is not a positive integer")
	}
	reservationID := uuid.New()
	path := awgPortPath(d.DeviceID, reservationID)
	payload := map[string]any{
		"action":           "reserve",
		"expectedVersion":  int64(0),
		"grantVersion":     route.GrantVersion,
		"deviceRevision":   route.Peer.DeviceRevision,
		"deliveryRevision": route.Peer.DeliveryRevision,
		"routeAttemptId":   route.AttemptID,
		"routeRevision":    routeRevision,
		"transport":        "tcp",
		"firstPort":        24011,
		"lastPort":         24013,
		"peerFirst":        24011,
	}
	if os.Getenv("ICESLAB_E4_PORT_BRIDGE") != "" {
		checkPanelKernelPorts(t, f, d.DeviceID, payload)
		return
	}

	expectAWGPortStatus(t, f, false, http.MethodGet, path, nil, f.origin, http.StatusUnauthorized)
	expectAWGPortStatus(t, f, false, http.MethodPut, path, payload, f.origin, http.StatusUnauthorized)
	expectAWGPortStatus(t, f, true, http.MethodPut, path, payload, "https://foreign.example.test", http.StatusForbidden)

	foreignAttempt := cloneAWGPortPayload(payload)
	foreignAttempt["routeAttemptId"] = uuid.New()
	expectAWGPortStatus(t, f, true, http.MethodPut, path, foreignAttempt, f.origin, http.StatusConflict)
	service := cloneAWGPortPayload(payload)
	service["firstPort"] = 24010
	expectAWGPortStatus(t, f, true, http.MethodPut, path, service, f.origin, http.StatusConflict)
	staleGrant := cloneAWGPortPayload(payload)
	staleGrant["grantVersion"] = route.GrantVersion + 1
	expectAWGPortStatus(t, f, true, http.MethodPut, path, staleGrant, f.origin, http.StatusConflict)
	unknownField := cloneAWGPortPayload(payload)
	unknownField["unexpected"] = "rejected"
	expectAWGPortStatus(t, f, true, http.MethodPut, path, unknownField, f.origin, http.StatusBadRequest)
	badRange := cloneAWGPortPayload(payload)
	badRange["lastPort"] = 65536
	expectAWGPortStatus(t, f, true, http.MethodPut, path, badRange, f.origin, http.StatusBadRequest)
	backwards := cloneAWGPortPayload(payload)
	backwards["firstPort"] = 24013
	backwards["lastPort"] = 24011
	expectAWGPortStatus(t, f, true, http.MethodPut, path, backwards, f.origin, http.StatusBadRequest)
	badPeer := cloneAWGPortPayload(payload)
	badPeer["peerFirst"] = 65535
	expectAWGPortStatus(t, f, true, http.MethodPut, path, badPeer, f.origin, http.StatusBadRequest)

	status, body := reserveWithStaleAWGWriter(t, f, route.Exit.NodeID, path, payload)
	if status != http.StatusOK {
		t.Fatalf("AWG port reserve status %d", status)
	}
	got := readAWGPortSnapshot(t, body)
	if got.Version != 1 || got.Status != "reserved" {
		t.Fatalf("AWG port reserve version/status %d/%s want 1/reserved", got.Version, got.Status)
	}
	checkAWGPortPreparation(t, f, d.DeviceID, reservationID, false)
	checkAWGPortExitLoss(t, f, d.DeviceID, reservationID, route.Exit.NodeID)
	checkAWGPortHostConflicts(t, f, route)
	status, body = f.request(t, true, http.MethodPut, path, payload, f.origin)
	if status != http.StatusOK {
		t.Fatalf("AWG port replay status %d", status)
	}
	got = readAWGPortSnapshot(t, body)
	if got.Version != 1 || got.Status != "reserved" {
		t.Fatal("identical AWG port replay mutated the reservation")
	}

	changedRange := cloneAWGPortPayload(payload)
	changedRange["firstPort"] = 24012
	changedRange["lastPort"] = 24014
	expectAWGPortStatus(t, f, true, http.MethodPut, path, changedRange, f.origin, http.StatusConflict)

	overlapID := uuid.New()
	overlapPath := awgPortPath(d.DeviceID, overlapID)
	overlap := cloneAWGPortPayload(changedRange)
	expectAWGPortStatus(t, f, true, http.MethodPut, overlapPath, overlap, f.origin, http.StatusConflict)

	udpID := uuid.New()
	udpPath := awgPortPath(d.DeviceID, udpID)
	udp := cloneAWGPortPayload(payload)
	udp["transport"] = "udp"
	status, body = f.request(t, true, http.MethodPut, udpPath, udp, f.origin)
	if status != http.StatusOK {
		t.Fatalf("AWG UDP port reserve status %d", status)
	}
	got = readAWGPortSnapshot(t, body)
	if got.Version != 1 || got.Status != "reserved" {
		t.Fatal("AWG UDP port reserve did not return 1/reserved")
	}

	status, body = f.request(t, true, http.MethodGet, path, nil, f.origin)
	if status != http.StatusOK {
		t.Fatalf("AWG port GET status %d", status)
	}
	got = readAWGPortSnapshot(t, body)
	if got.Version != 1 || got.Status != "reserved" {
		t.Fatal("AWG port GET changed the reservation")
	}
	unknownPath := awgPortPath(d.DeviceID, uuid.New())
	expectAWGPortStatus(t, f, true, http.MethodGet, unknownPath, nil, f.origin, http.StatusNotFound)

	revoke := map[string]any{"action": "revoke", "expectedVersion": int64(1)}
	status, body = f.request(t, true, http.MethodPut, path, revoke, f.origin)
	if status != http.StatusOK {
		t.Fatalf("AWG port revoke status %d", status)
	}
	got = readAWGPortSnapshot(t, body)
	if got.Version != 3 || got.Status != "released" {
		t.Fatalf("AWG port revoke version/status %d/%s want 3/released", got.Version, got.Status)
	}
	checkAWGPortPreparation(t, f, d.DeviceID, reservationID, true)
	status, body = f.request(t, true, http.MethodGet, path, nil, f.origin)
	if status != http.StatusOK {
		t.Fatalf("AWG released port GET status %d", status)
	}
	got = readAWGPortSnapshot(t, body)
	if got.Version != 3 || got.Status != "released" {
		t.Fatal("AWG released port GET did not preserve terminal state")
	}
	expectAWGPortStatus(t, f, true, http.MethodPut, path, payload, f.origin, http.StatusConflict)

	replacementID := uuid.New()
	replacementPath := awgPortPath(d.DeviceID, replacementID)
	status, body = f.request(t, true, http.MethodPut, replacementPath, payload, f.origin)
	if status != http.StatusOK {
		t.Fatalf("AWG new reservation status %d", status)
	}
	got = readAWGPortSnapshot(t, body)
	if got.Version != 1 || got.Status != "reserved" {
		t.Fatal("new AWG reservation was not allowed after release")
	}
	checkSentAWGPort(t, f, d.DeviceID, replacementID, payload, foreign)

	checkAWGPortDualTransport(t, f, route.Exit.NodeID, d.DeviceID, udp)
	status, body = f.request(t, true, http.MethodPut, udpPath, revoke, f.origin)
	if status != http.StatusOK {
		t.Fatalf("AWG UDP revoke status %d", status)
	}
	got = readAWGPortSnapshot(t, body)
	if got.Version != 3 || got.Status != "released" {
		t.Fatal("AWG UDP revoke did not release")
	}
}
