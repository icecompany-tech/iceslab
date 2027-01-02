package parity_test

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"testing"
	"time"

	"github.com/google/uuid"
	panelapp "github.com/icecompany-tech/iceslab/apps/panel/internal/app"
	fleet "github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/contract"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/awgports"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/contract/productaccess"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

func checkPortRoster(t *testing.T, root, stage string) {
	t.Helper()
	writeE4BridgeMarker(t, filepath.Join(root, stage))
	waitE4BridgeMarkerEvery(t, filepath.Join(root, stage+".checked"), 10*time.Millisecond)
}

// The controller exchanges prepared intent pins with the disposable exit.
// No cleanup receipt is accepted from the filesystem.
func checkPanelKernelPorts(t *testing.T, f productAccessOperator, device uuid.UUID, base map[string]any) {
	dir := validateE4BridgeDir(t, os.Getenv("ICESLAB_E4_PORT_BRIDGE"))
	real, err := filepath.EvalSymlinks(dir)
	if err != nil || real != dir || !regexp.MustCompile("^/tmp/iceslab-t15-[a-zA-Z0-9]{8}/bridge$").MatchString(dir) || os.Getenv("ICESLAB_E4_AWG_GENERATION") != "1" {
		t.Fatal("isolated port bridge required")
	}
	path := func(name string) string { return filepath.Join(dir, name) }
	signal := func(name string) { writeE4BridgeMarker(t, path(name)) }
	wait := func(name string) { waitE4BridgeMarkerEvery(t, path(name), 10*time.Millisecond) }
	read := func(name string, size int64) []byte {
		info, e := os.Lstat(path(name))
		if e != nil || info.Mode() != 0600 || info.Size() != size {
			t.Fatal("invalid kernel evidence")
		}
		b, e := os.ReadFile(path(name))
		if e != nil || int64(len(b)) != size {
			t.Fatal("kernel evidence read")
		}
		return b
	}
	router := os.Getenv("ICESLAB_E4_PORT_ROUTER") == "1"
	remote := os.Getenv("ICESLAB_E4_PORT_WITHDRAW") == "1"
	install := os.Getenv("ICESLAB_E4_PORT_INSTALL") == "1"
	if install && !remote {
		t.Fatal("installation requires exit withdrawal")
	}
	if remote && !router {
		t.Fatal("withdraw requires isolated router")
	}
	t.Setenv("ICESLAB_AWG_PORT_WITHDRAW", "")
	if remote {
		t.Setenv("ICESLAB_AWG_PORT_WITHDRAW", "1")
	}
	wait("lab-ready")
	root := os.Getenv("ICESLAB_E4_AWG_BRIDGE_DIR")
	for _, name := range []string{"port.pem", "port.priv", "port.exit", "client.crt", "ca.crt"} {
		b, e := os.ReadFile(filepath.Join(root, name))
		if e != nil || len(b) == 0 || len(b) > 8192 {
			t.Fatal("missing test identity")
		}
		if name == "port.pem" || name == "port.priv" {
			b, e = base64.StdEncoding.DecodeString(string(b))
			if e != nil {
				t.Fatal("exit identity encoding")
			}
			if name == "port.pem" {
				name = "server.crt"
			} else {
				name = "server.key"
			}
		}
		file, e := os.OpenFile(path(name), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if e != nil {
			t.Fatal("private identity")
		}
		n, e := file.Write(b)
		if file.Close() != nil || e != nil || n != len(b) {
			t.Fatal("copy test identity")
		}
	}
	type mapping struct {
		proto    string
		id, next uuid.UUID
		body     map[string]any
		p        awgports.Publication
		intent   [32]byte
		pending  awgPortSnapshot
		confirm  func()
	}
	var items []*mapping
	scheduled := os.Getenv("ICESLAB_E4_PORT_SCHEDULED") == "1"
	urgent := os.Getenv("ICESLAB_E4_PORT_URGENT") == "1"
	missed := os.Getenv("ICESLAB_E4_PORT_MISSED") == "1"
	wake := os.Getenv("ICESLAB_E4_PORT_WAKE") == "1"
	if wake && !missed {
		t.Fatal("wake requires a missed withdrawal")
	}
	if missed && !urgent {
		t.Fatal("missing installer withdrawal mode")
	}
	if urgent && (!scheduled || !remote) {
		t.Fatal("early withdrawal requires scheduled install")
	}
	var installer *portInstallLab
	var session func() *portSession
	var disconnected *portSession
	if scheduled {
		if !install {
			t.Fatal("scheduled mode needs installation")
		}
		t.Setenv("ICESLAB_AWG_PORT_RECOVER_INSTALL", "1")
		installer = startPortInstaller(t, f, device)
		defer installer.stop(t)
	}
	tx := func(fn func(pgx.Tx) error) error {
		return pgx.BeginTxFunc(f.ctx, f.pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, fn)
	}
	put := func(id uuid.UUID, body map[string]any, want awgPortSnapshot) {
		t.Helper()
		code, v := f.request(t, true, http.MethodPut, awgPortPath(device, id), body, f.origin)
		if code != 200 || readAWGPortSnapshot(t, v) != want {
			t.Fatalf("kernel port %s status %d", want.Status, code)
		}
	}
	check := func(m *mapping, expected awgPortSnapshot, slots, proofs int) {
		t.Helper()
		code, v := f.request(t, true, http.MethodGet, awgPortPath(device, m.id), nil, f.origin)
		if code != 200 || readAWGPortSnapshot(t, v) != expected {
			t.Fatal("kernel port version")
		}
		var n, k int
		if f.pool.QueryRow(f.ctx, "SELECT (SELECT count(*) FROM panel.awg_port_reservation_slots WHERE reservation_id=$1),(SELECT count(*) FROM panel.awg_port_cleanup_receipts WHERE installation_id=$2)", m.id, m.p.Installation).Scan(&n, &k) != nil || n != slots || k != proofs {
			t.Fatal("unexpected slot or receipt count")
		}
	}
	for _, proto := range []string{"tcp", "udp"} {
		m := &mapping{proto: proto, id: uuid.New(), next: uuid.New(), body: cloneAWGPortPayload(base)}
		m.body["transport"], m.body["lastPort"], m.body["peerFirst"] = proto, 24012, 31011
		if router {
			m.body["peerFirst"] = 24011
		}
		put(m.id, m.body, awgPortSnapshot{1, "reserved"})
		if scheduled {
			if proto == "tcp" {
				var generation uuid.UUID
				if f.pool.QueryRow(f.ctx, `SELECT (j.plan#>>'{exit,generation}')::uuid FROM panel.awg_port_reservations r JOIN panel.native_gre_journal j ON j.link_id::text=r.proof#>>'{Proof,LinkID}' WHERE r.id=$1 AND j.status='active' AND j.plan->>'attemptId'=r.proof#>>'{Request,AttemptID}'`, m.id).Scan(&generation) != nil || generation == uuid.Nil {
					t.Fatal("missing route generation")
				}
				writeE4BridgeFile(t, path("port.generation"), generation.String())
				signal("issued")
				wait("listening")
			}
			installer.submit(t, m.id, proto == "tcp")
			applied, confirm := installer.wait(t, dir, proto, m.id)
			m.p, m.intent, m.confirm = applied.Publication, applied.Intent, confirm
			check(m, awgPortSnapshot{2, "applying"}, 2, 0)
			signal(proto + ".armed")
			items = append(items, m)
			continue
		}
		if e := tx(func(q pgx.Tx) error {
			var err error
			m.p, err = panelapp.BeginAWGPortApplication(f.ctx, q, device, m.id, 1)
			return err
		}); e != nil {
			kind := peerRouteErrorClass(e)
			switch {
			case errors.Is(e, productaccess.ErrConflict):
				kind = "conflict"
			case errors.Is(e, awgports.ErrChanged):
				kind = "changed"
			case errors.Is(e, pgx.ErrNoRows):
				kind = "absent"
			}
			t.Fatalf("kernel dispatch %s result=%s", proto, kind)
		}
		check(m, awgPortSnapshot{2, "applying"}, 2, 0)
		b, e := json.Marshal(m.p)
		if e != nil {
			t.Fatal("kernel publication")
		}
		if !install {
			writeE4BridgeFile(t, path(proto+".plan"), string(b))
		}
		items = append(items, m)
	}
	a, b := items[0].p, items[1].p
	if a.Installation == b.Installation || a.Generation != b.Generation || a.Proof != b.Proof || a.RouteDigest != b.RouteDigest || a.Request.AttemptID != b.Request.AttemptID || a.Proof.PeerIP.String() != "10.66.66.2" || a.Proof.LocalIP.String() != "10.77.0.11" {
		t.Fatal("inconsistent port plans")
	}
	var leaf []byte
	if f.pool.QueryRow(f.ctx, "SELECT leaf_sha256 FROM panel.awg_port_exit_pins WHERE node_id=$1 AND generation=$2", a.Proof.ExitNodeID, a.Generation).Scan(&leaf) != nil || len(leaf) != 32 {
		t.Fatal("missing exit pin")
	}
	transport := fleet.NewUserTransport(fleet.NewNodes(f.pool))

	defer transport.CloseIdleConnections()
	if !scheduled {
		if install {
			writeE4BridgeFile(t, path("port.generation"), a.Generation.String())
		}
		signal("issued")
		if install {
			wait("listening")
			for _, m := range items {
				p := m.p
				prepared, err := panelapp.PrepareAWGPortInstall(f.ctx, f.pool, p)
				if err != nil {
					t.Fatalf("prepare %s %T", m.proto, err)
				}
				m.intent = prepared.Intent()
				if m.intent == [32]byte{} {
					t.Fatal("missing intent")
				}
				r, b := p.Request, p.Proof
				command := fleet.PortInstallCommand{Node: b.ExitNodeID, Generation: p.Generation, Installation: p.Installation, Reservation: r.ID, Version: 2,
					Device: r.DeviceID, Lease: b.LeaseID, LeaseVersion: b.LeaseVersion, Local: b.LocalIP, Peer: b.PeerIP, Transport: r.Transport, First: uint16(r.First),
					Last: uint16(r.Last), PeerFirst: uint16(r.PeerFirst), Link: b.LinkID, Attempt: r.AttemptID, Revision: uint64(r.RouteRevision),
					Plan: p.RouteDigest, Until: b.RouteDeadline.Unix(), Scope: fmt.Sprintf("%x", p.CleanupScope())}
				refuse := func(intent [32]byte) {
					t.Helper()
					command.Intent = fmt.Sprintf("%x", intent)
					if ack, verify, e := transport.InstallPort(f.ctx, command, [32]byte(leaf)); !errors.Is(e, fleet.ErrAgentUnconfirmed) || verify != nil || ack != [32]byte{} {
						t.Fatal("accepted invalid or repeated arm")
					}
				}
				wrong := m.intent
				wrong[0] ^= 1
				refuse(wrong)
				signal(m.proto + ".disabled")
				wait(m.proto + ".checked")
				armed := make(chan error, 1)
				go func() { armed <- prepared.Arm(f.ctx, f.pool) }()
				if m.proto == "tcp" {
					wait("arm.dispatched")
					lockErr := tx(func(q pgx.Tx) error {
						var revision int64
						return q.QueryRow(f.ctx, "SELECT revision FROM panel.awg_port_reservations WHERE id=$1 FOR UPDATE NOWAIT", m.id).Scan(&revision)
					})
					signal("arm.locked")
					var pgErr *pgconn.PgError
					if !errors.As(lockErr, &pgErr) || pgErr.Code != "55P03" {
						t.Fatal("dispatched ARM did not hold reservation lock")
					}
				}
				if e := <-armed; e != nil {
					t.Fatalf("arm %s %T", m.proto, e)
				}
				if prepared.Arm(f.ctx, f.pool) == nil {
					t.Fatal("second application pin")
				}
				refuse(m.intent)
				check(m, awgPortSnapshot{2, "applying"}, 2, 0)
				signal(m.proto + ".armed")
			}
		} else {
			for _, m := range items {
				wait(m.proto + ".prepared")
				m.intent = [32]byte(read(m.proto+".intent", 32))
				if tx(func(q pgx.Tx) error { return awgports.PinIntent(f.ctx, q, m.p, m.intent) }) != nil {
					t.Fatal("kernel controller pin")
				}
				signal(m.proto + ".pinned")
			}

		}
	}
	wait("live")
	// The same live kernel must reject a swapped TCP/UDP mapping and
	// a swapped journal. This observation must never advance the lease.
	probe := func(stage string) {
		t.Helper()
		for i, m := range items {
			p := m.p
			scope, intent := p.CleanupScope(), m.intent
			if stage == "scope" {
				scope = items[1-i].p.CleanupScope()
			}
			if stage == "intent" {
				intent = items[1-i].intent
			}
			verify, e := transport.CheckPortPermit(f.ctx, p.Proof.ExitNodeID, p.Generation, p.Installation, m.id, scope, intent, [32]byte(leaf))
			if stage == "live" || stage == "empty" && (m.proto == "udp" || remote) {
				if e != nil || verify == nil || tx(func(q pgx.Tx) error { return verify(f.ctx, fleet.NewNodes(q)) }) != nil {
					t.Fatalf("unconfirmed kernel permit %s", m.proto)
				}
			} else if !errors.Is(e, fleet.ErrAgentUnconfirmed) || verify != nil {
				t.Fatalf("unexpected permit %s", stage)
			}
			if stage != "closed" && stage != "empty" {
				check(m, awgPortSnapshot{2, "applying"}, 2, 0)
			}
		}
	}
	probe("scope")
	probe("intent")
	probe("live")
	if !time.Now().Before(a.Proof.RouteDeadline.Truncate(time.Second)) || items[0].intent == items[1].intent {
		t.Fatal("invalid active route")
	}
	f.advanceCache(time.Minute + time.Second)
	pending := awgPortSnapshot{3, "withdrawing"}
	activate := os.Getenv("ICESLAB_E4_PORT_ACTIVATE") == "1"
	for _, m := range items {
		m.pending = pending
	}
	withdraw := func(i int) {
		m := items[i]
		check(m, awgPortSnapshot{2, "applying"}, 2, 0)
		put(m.id, map[string]any{"action": "revoke", "expectedVersion": 2}, m.pending)
		check(m, m.pending, 2, 0)
	}
	if router {
		if !activate || a.Request.PeerFirst != 24011 || b.Request.PeerFirst != 24011 {
			t.Fatal("router mapping")
		}
		for _, m := range items {
			m.pending = awgPortSnapshot{4, "withdrawing"}
			if scheduled {
				m.confirm()
			} else {
				got, err := panelapp.ConfirmAWGPortActivation(f.ctx, f.pool, device, m.id, kernelObserver(t, dir, m.proto, nil))
				if err != nil || got != (awgports.Status{Version: 3, Status: "active"}) {
					t.Fatalf("router activation %s", m.proto)
				}
			}
			check(m, awgPortSnapshot{3, "active"}, 2, 0)
		}
		checkRouterPortExport(t, f, a, func(i int) {
			m := items[i]
			check(m, awgPortSnapshot{3, "active"}, 2, 0)
			put(m.id, map[string]any{"action": "revoke", "expectedVersion": 3}, m.pending)
			check(m, m.pending, 2, 0)
		})
		// Only the leader schedules periodic work. Relinquish election
		// before starting the isolated cleanup worker.
		if scheduled {
			installer.stop(t)
		}
		signal("activation.checked")
	} else if activate {
		lost := os.Getenv("ICESLAB_E4_PORT_LOSS") == "1"
		if !lost {
			items[0].pending = awgPortSnapshot{4, "withdrawing"}
		}
		checkKernelActivation(t, f, dir, a, device, items[0].id, items[1].id, func(i int) {
			if i == 0 && !lost {
				check(items[0], awgPortSnapshot{3, "active"}, 2, 0)
				check(items[1], awgPortSnapshot{2, "applying"}, 2, 0)
				put(items[0].id, map[string]any{"action": "revoke", "expectedVersion": 3}, items[0].pending)
				check(items[0], items[0].pending, 2, 0)
			} else {
				withdraw(i)
			}
		})
	} else {
		withdraw(0)
		withdraw(1)
	}
	signal("revoked")
	wait("empty")
	if remote {
		for n := range 2 {
			for i, m := range items {
				p := m.p
				scope, intent := p.CleanupScope(), m.intent
				if n == 0 {
					scope = items[1-i].p.CleanupScope()
				} else {
					intent = items[1-i].intent
				}
				if e := transport.WithdrawPort(f.ctx, p.Proof.ExitNodeID, p.Generation, p.Installation, m.id, m.pending.Version, scope, intent, [32]byte(leaf)); !errors.Is(e, fleet.ErrAgentUnconfirmed) {
					t.Fatal("crossed withdrawal accepted")
				}
			}
		}
	}
	probe("empty")
	for _, m := range items {
		check(m, m.pending, 2, 0)
	}
	signal("empty.checked")

	reconcile := func(m *mapping) (awgports.Status, error) {
		return panelapp.ReconcileAWGPortCleanup(f.ctx, f.pool, device, m.id, m.pending.Version)
	}
	stages := []string{"closed", "forged"}
	if remote {
		wait("withdraw.ready")
		scheduledPortCleanup(t, f, dir, b.Request.ID, false)
		for _, m := range items {
			check(m, m.pending, 2, 0)
		}
		signal("withdraw.closed")
		stages = []string{"closed"}
	}
	for _, stage := range stages {
		wait(stage)
		if stage == "closed" {
			probe("closed")
		}
		for _, m := range items {
			if got, e := reconcile(m); e == nil || got != (awgports.Status{}) {
				t.Fatal("premature kernel receipt")
			}
			check(m, m.pending, 2, 0)
			expectAWGPortStatus(t, f, true, http.MethodPut, awgPortPath(device, m.next), m.body, f.origin, 409)
			expectAWGPortStatus(t, f, true, http.MethodGet, awgPortPath(device, m.next), nil, f.origin, 404)
		}
		signal(stage + ".checked")
	}
	if remote {
		wait("withdraw.idle")
		scheduledPortCleanup(t, f, dir, b.Request.ID, true)
		signal("withdraw.drained")
	} else if router {
		wait("partial")
		scheduledPortCleanup(t, f, dir, b.Request.ID, false)
		check(items[0], awgPortSnapshot{5, "released"}, 0, 1)
		check(items[1], items[1].pending, 2, 0)
		var onlyUDP bool
		if f.pool.QueryRow(f.ctx, `SELECT count(*)=1 AND bool_and(reservation_id=$1 AND next_attempt_at>clock_timestamp()) FROM panel.awg_port_cleanup_queue`, b.Request.ID).Scan(&onlyUDP) != nil || !onlyUDP {
			t.Fatal("wrong pending cleanup")
		}
		expectAWGPortStatus(t, f, true, http.MethodPut, awgPortPath(device, items[1].next), items[1].body, f.origin, 409)
		signal("partial.checked")
	}
	wait("clean")
	if router {
		if !remote {
			scheduledPortCleanup(t, f, dir, b.Request.ID, true)
		}
		var empty bool
		if f.pool.QueryRow(f.ctx, "SELECT NOT EXISTS(SELECT FROM panel.awg_port_cleanup_queue)").Scan(&empty) != nil || !empty {
			t.Fatal("completed cleanup still queued")
		}
		for _, m := range items {
			check(m, awgPortSnapshot{5, "released"}, 0, 1)
		}
	}
	if scheduled {
		checkPortRoster(t, root, "ports-drained")
	}
	f.advanceCache(time.Minute + time.Second)
	for i, m := range items {
		for range 2 {
			if got, e := reconcile(m); e != nil || got != (awgports.Status{Status: "released", Version: m.pending.Version + 1}) {
				t.Fatalf("missing kernel receipt %s", m.proto)
			}
		}
		check(m, awgPortSnapshot{m.pending.Version + 1, "released"}, 0, 1)
		attempt, e := uuid.Parse(string(read(m.proto+".attempt", 32)))
		if e != nil || attempt == uuid.Nil {
			t.Fatal("cleanup marker")
		}
		sum := sha256.Sum256(append(m.intent[:], attempt[:]...))
		var n int
		if f.pool.QueryRow(f.ctx, "SELECT count(*) FROM panel.awg_port_cleanup_receipts WHERE installation_id=$1 AND cleanup_id=$2 AND intent=$3 AND record_sha256=$4 AND withdrawal=$5", m.p.Installation, attempt, m.intent[:], sum[:], m.pending.Version).Scan(&n) != nil || n != 1 {
			t.Fatal("different durable cleanup")
		}
		if i == 0 && !router {
			check(items[1], items[1].pending, 2, 0)
		}
		put(m.next, m.body, awgPortSnapshot{1, "reserved"})
		if i == 0 || scheduled && outageTransport() == "udp" {
			put(m.next, map[string]any{"action": "revoke", "expectedVersion": 1}, awgPortSnapshot{3, "released"})
		}
	}
	if !install {
		signal("released")
		wait("observed")
	}
	if install {
		var startInstaller func() *portInstallLab
		if scheduled {
			mark := installer.mark
			work, active := portSessionPool(t, f)
			if active != nil {
				defer work.Close()
				session = active.Load
			}
			// Exercise both installer modes independently of the cleanup worker.
			if !urgent {
				t.Setenv("ICESLAB_AWG_PORT_WITHDRAW", "")
			}
			startInstaller = func() *portInstallLab {
				s := startPortInstallerWithPool(t, f, device, work, wake)
				s.mark = mark
				return s
			}
			installer = startInstaller()
			t.Setenv("ICESLAB_AWG_PORT_WITHDRAW", "1")
			defer installer.stop(t)
		}
		// Discard one successful PREPARE result, then one successful OPEN result.
		// Neither uncertain operation may be repeated or counted as activation.
		for _, stage := range []string{"prepare", "arm"} {
			m := &mapping{id: uuid.New(), body: items[0].body}
			put(m.id, m.body, awgPortSnapshot{1, "reserved"})
			var before int64
			if scheduled {
				if wake && stage == "arm" && (f.pool.QueryRow(f.ctx, "SELECT coalesce(max(id),0) FROM panel_scheduler.river_job").Scan(&before) != nil || before <= 0) {
					t.Fatal("missing pre-install watermark")
				}
				installer.submit(t, m.id, false)
				installer.job(t, m.id, "discarded")
				if f.pool.QueryRow(f.ctx, "SELECT installation_id FROM panel.awg_port_reservations WHERE id=$1 AND device_id=$2", m.id, device).Scan(&m.p.Installation) != nil || m.p.Installation == uuid.Nil {
					t.Fatal("uncertain dispatch identity")
				}
				check(m, pending, 2, 0)
			} else {
				if tx(func(q pgx.Tx) error {
					var e error
					m.p, e = panelapp.BeginAWGPortApplication(f.ctx, q, device, m.id, 1)
					return e
				}) != nil {
					t.Fatal("dispatch before lost reply")
				}
				prepared, e := panelapp.PrepareAWGPortInstall(f.ctx, f.pool, m.p)
				if stage == "prepare" {
					if e == nil || prepared.Intent() != [32]byte{} {
						t.Fatal("lost prepare acknowledged")
					}
				} else if e != nil || prepared.Arm(f.ctx, f.pool) == nil {
					t.Fatal("lost arm acknowledged or not submitted")
				}
				check(m, awgPortSnapshot{2, "applying"}, 2, 0)

			}
			signal(stage + ".lost")
			wait(stage + ".inspected")
			if !scheduled {
				put(m.id, map[string]any{"action": "revoke", "expectedVersion": 2}, pending)
			}
			if stage == "prepare" {
				if _, e := panelapp.ReconcileAWGPortWithdrawal(f.ctx, f.pool, device, m.id, 3); !errors.Is(e, fleet.ErrPortPrepared) {
					t.Fatalf("missing withdrawal pin recovery %T", e)
				}
				check(m, pending, 2, 0)
			}
			reconcile := panelapp.ReconcileAWGPortWithdrawal
			if urgent && stage == "arm" {
				if missed {
					wait("urgent.missed")
					wait("urgent.live")
				} else {
					wait("urgent.closed")
				}
				check(m, pending, 2, 0)
				next := uuid.New()
				expectAWGPortStatus(t, f, true, http.MethodPut, awgPortPath(device, next), m.body, f.origin, 409)
				expectAWGPortStatus(t, f, true, http.MethodGet, awgPortPath(device, next), nil, f.origin, 404)
				signal("urgent.pending")
				if missed {
					if !wake {
						// Relinquish River leadership before starting the recovery
						// scheduler. The installer has no periodic jobs of its own.
						installer.stop(t)
					}
					scheduledOutageCleanup(t, f, dir, "urgent", m.id, m.p.Installation, before)
					check(m, awgPortSnapshot{4, "released"}, 0, 1)
					signal("urgent.recovered")
					if !wake {
						installer = startInstaller()
						defer installer.stop(t)
					}
				}
				// After River has committed this must be a local read only.
				reconcile = panelapp.ReconcileAWGPortCleanup
			}
			got, e := reconcile(f.ctx, f.pool, device, m.id, 3)
			if e != nil || got != (awgports.Status{Version: 4, Status: "released"}) {
				t.Fatalf("lost %s cleanup %T", stage, e)
			}
			check(m, awgPortSnapshot{4, "released"}, 0, 1)
			signal(stage + ".clean")
			wait(stage + ".retired")
		}
	}
	// Lose either the lookup service before ARM or the issuing transaction
	// while ARM is in flight. The original worker must handle the refusal.
	if scheduled {
		if f.lookupCLI == nil {
			t.Fatal("missing lookup command")
		}
		source := items[0]
		if outageTransport() == "udp" {
			if !router || !sessionLossLab() || affirmativeBeforeLoss(t) != 6 {
				t.Fatal("UDP interruption requires final check")
			}
			source = items[1]
		}
		m := &mapping{id: uuid.New(), next: uuid.New(), body: source.body}
		put(m.id, m.body, awgPortSnapshot{1, "reserved"})
		installer.submit(t, m.id, false)
		wait("outage.disabled")
		installer.job(t, m.id, "running")
		if f.pool.QueryRow(f.ctx, `SELECT installation_id FROM panel.awg_port_reservations r
 WHERE id=$1 AND device_id=$2 AND phase='applying' AND revision=2 AND transport=$3
 AND NOT EXISTS(SELECT FROM panel.awg_port_anchors a WHERE a.installation_id=r.installation_id)`, m.id, device, outageTransport()).Scan(&m.p.Installation) != nil || m.p.Installation == uuid.Nil {
			t.Fatal("outage preparation identity")
		}
		check(m, awgPortSnapshot{2, "applying"}, 2, 0)
		if sessionLossLab() {
			signal("session.prepared")
			wait("session.arm")
			if openLossLab() {
				wait("session.open-arrived")
				check(m, awgPortSnapshot{2, "applying"}, 2, 0)
			}
			disconnected = session()
			checkLostPortSession(t, f, disconnected, m.id, m.p.Installation, signal, wait)
		} else {
			f.lookupCLI.stop()
			signal("outage.offline")
		}
		installer.job(t, m.id, "discarded")
		check(m, pending, 2, 0)
		var pinned bool
		if f.pool.QueryRow(f.ctx, `SELECT EXISTS(SELECT FROM panel.awg_port_anchors WHERE installation_id=$1 AND octet_length(intent)=32)
 AND EXISTS(SELECT FROM panel.awg_port_cleanup_queue WHERE reservation_id=$2)`, m.p.Installation, m.id).Scan(&pinned) != nil || !pinned {
			t.Fatal("outage unconfirmed intent")
		}
		expectAWGPortStatus(t, f, true, http.MethodPut, awgPortPath(device, m.next), m.body, f.origin, 409)
		if sessionLossLab() {
			if current := session(); current == nil || current.pid == 0 || current.pid == disconnected.pid {
				t.Fatal("no replacement session")
			}
			signal("session.withdrawn")
		} else {
			f.lookupCLI.start()
			signal("outage.restarted")
		}
		wait("outage.denied")
		check(m, pending, 2, 0)
		installer.stop(t)
		scheduledOutageCleanup(t, f, dir, "outage", m.id, m.p.Installation, 0)
		check(m, awgPortSnapshot{4, "released"}, 0, 1)
		// Read the completed result again. Neither read may issue another RPC.
		for range 2 {
			got, e := panelapp.ReconcileAWGPortWithdrawal(f.ctx, f.pool, device, m.id, 3)
			if e != nil || got != (awgports.Status{Version: 4, Status: "released"}) {
				t.Fatal("outage withdrawal unconfirmed")
			}
			check(m, awgPortSnapshot{4, "released"}, 0, 1)
		}
		signal("outage.clean")
		wait("outage.retired")
		put(m.next, m.body, awgPortSnapshot{1, "reserved"})
		if outageTransport() == "udp" {
			// Keep the freshly reissued UDP range for the revoke-before-pin race.
			items[1].next = m.next
		} else {
			put(m.next, map[string]any{"action": "revoke", "expectedVersion": 1}, awgPortSnapshot{3, "released"})
		}
	}
	if scheduled {
		var count int
		if f.pool.QueryRow(f.ctx, "SELECT count(*) FROM panel_scheduler.river_job WHERE kind='awg_port_install' AND id>$1", installer.mark).Scan(&count) != nil || count != 5 {
			t.Fatal("extra port install job")
		}
		signal("installer.checked")
	}
	// Try to activate the replacement UDP range after its revoke has won.
	replacement := &mapping{proto: "race", id: items[1].next}
	if tx(func(q pgx.Tx) error {
		var e error
		replacement.p, e = panelapp.BeginAWGPortApplication(f.ctx, q, device, replacement.id, 1)
		return e
	}) != nil || replacement.p.Installation == b.Installation {
		t.Fatal("replacement dispatch")
	}
	if install {
		prepared, e := panelapp.PrepareAWGPortInstall(f.ctx, f.pool, replacement.p)
		if e != nil {
			t.Fatalf("replacement preparation failed remaining_ms=%d", time.Until(replacement.p.Proof.RouteDeadline).Milliseconds())
		}
		replacement.intent = prepared.Intent()
		if scheduled {
			check(replacement, awgPortSnapshot{2, "applying"}, 2, 0)
		} else {
			verifyAWGPinAfterRevoke(t, f, replacement.p, replacement.intent)
			if prepared.Arm(f.ctx, f.pool) == nil {
				t.Fatal("stale pin armed after revoke")
			}
			check(replacement, pending, 2, 0)
		}
		signal("race-issued")
	} else {
		data, e := json.Marshal(replacement.p)
		if e != nil {
			t.Fatal("replacement plan")
		}
		writeE4BridgeFile(t, path("race.plan"), string(data))
		signal("race-issued")
		wait("race.prepared")
		replacement.intent = [32]byte(read("race.intent", 32))
		verifyAWGPinAfterRevoke(t, f, replacement.p, replacement.intent)
		check(replacement, pending, 2, 0)
		signal("race.refused")

	}
	wait("race-closed")
	if install {
		signal("released")
		wait("observed")
	}
	if router && !scheduled {
		checkAbandonedPortClaim(t, f, device, replacement.id)
	}
}

// Hold the withdrawing row uncommitted. The pin reads applying from
// its statement snapshot. Prove the exact backend waits on this writer
// before publishing the new state. Never commit the competing pin.
func verifyAWGPinAfterRevoke(t *testing.T, f productAccessOperator, p awgports.Publication, intent [32]byte) {
	ctx, cancel := context.WithTimeout(f.ctx, 4*time.Second)
	defer cancel()
	withdraw, e := f.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if e != nil {
		t.Fatal("withdrawal transaction")
	}
	defer withdraw.Rollback(context.Background())
	r := p.Request
	if got, err := awgports.Withdraw(ctx, withdraw, r.DeviceID, r.ID, 2); err != nil || got != (awgports.Status{Version: 3, Status: "withdrawing"}) {
		t.Fatal("competing withdrawal")
	}
	pin, e := f.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if e != nil {
		t.Fatal("pin transaction")
	}
	holder, waiter := int64(withdraw.Conn().PgConn().PID()), int64(pin.Conn().PgConn().PID())
	result := make(chan error, 1)
	go func() {
		err := awgports.PinIntent(ctx, pin, p, intent)
		if pin.Rollback(context.Background()) != nil {
			err = errors.New("pin rollback")
		}
		result <- err
	}()
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	var observed bool
	for ctx.Err() == nil && !observed {
		if f.pool.QueryRow(ctx, "SELECT $1::int=ANY(pg_blocking_pids($2::int))", holder, waiter).Scan(&observed) != nil {
			break
		}
		if !observed {
			select {
			case <-result:
				t.Fatal("pin did not wait for withdrawal")
			case <-ticker.C:
			case <-ctx.Done():
			}
		}
	}
	if !observed || withdraw.Commit(ctx) != nil {
		cancel()
		_ = withdraw.Rollback(context.Background())
		<-result
		t.Fatal("missing concurrent writer")
	}
	if err := <-result; err == nil {
		t.Fatal("application pin accepted after competing withdrawal")
	} else if !errors.Is(err, pgx.ErrNoRows) {
		t.Fatal("unexpected application pin error")
	}
	var n int
	if f.pool.QueryRow(ctx, "SELECT count(*) FROM panel.awg_port_anchors WHERE installation_id=$1", p.Installation).Scan(&n) != nil || n != 0 {
		t.Fatal("stale activation anchor")
	}
}
