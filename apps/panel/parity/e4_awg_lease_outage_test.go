package parity_test

import (
	"bytes"
	"context"
	"crypto/x509"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"testing"
	"time"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/awgdevices"
	wire "github.com/icecompany-tech/iceslab/packages/contract"
	"github.com/jackc/pgx/v5"
)

func leaseOutage() bool { return os.Getenv("ICESLAB_E4_AWG_OUTAGE") == "1" }

type leaseTestLink struct {
	relay *e4PersonalRelay
	pki   greR2PKI
}

// The panel scheduler is stopped. Neither the database nor the bridge
// advances time. The kernel must close B even while the old config remains.
func (s ownerSimulator) checkLeaseOutage(t *testing.T, link leaseTestLink, r awgDeliveryReceipt, end int64, b awgdevices.Device, probe func(string, int64, ...awgdevices.Device)) {
	target := s.endpoint.Target
	cmd := wire.AWGDeviceLease{ExpiresAt: end, Snapshot: wire.AWGDeviceSnapshot{
		UserID: s.ownerID.String(), ProfileID: s.endpoint.ProfileID.String(), BindingID: target.BindingID.String(),
		Version: r.revision, BindingDigest: r.digest, Devices: []wire.AWGDevice{{DeviceID: b.DeviceID.String(), PublicKey: b.PublicKey, AllowedIP: b.PeerIP.String(), PSKSHA256: b.PSKSHA256}},
	}}
	raw, err := json.Marshal(cmd)
	if err != nil {
		t.Fatal("encode last scheduled command")
	}
	digest := wire.AWGDeviceSnapshotDigest(raw)
	type stamp struct {
		row          string
		touched, due time.Time
		lastJob      int64
	}
	snapshot := func() stamp {
		t.Helper()
		var x stamp
		err := s.f.pool.QueryRow(s.f.ctx, `SELECT xmin::text,touched_at,next_check_at,
   COALESCE((SELECT max(id) FROM panel_scheduler.river_job WHERE kind='awg_devices_reconcile'),0)
   FROM panel.awg_deliveries WHERE binding_id=$1 AND owner_id=$2 AND node_id=$3 AND profile_id=$4
   AND leased AND phase='active' AND lease_attempt=4 AND lease_expires_at=$5 AND lease_digest=$6
   AND lease_pending_until=0 AND revision=$7 AND confirmed_devices=ARRAY[$8::uuid]`,
			target.BindingID, s.ownerID, target.NodeID, s.endpoint.ProfileID, end, digest, r.revision, b.DeviceID).
			Scan(&x.row, &x.touched, &x.due, &x.lastJob)
		if err != nil || x.lastJob <= 0 {
			t.Fatal("missing original active receipt")
		}
		return x
	}
	initial := snapshot()
	assertPeer := func(live bool) {
		t.Helper()
		err := pgx.BeginTxFunc(s.f.ctx, s.f.pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
			ref, err := awgdevices.ResolvePeerTarget(s.f.ctx, tx, b.Identity)
			if !live {
				if !errors.Is(err, awgdevices.ErrDeliveryChanged) || ref != (awgdevices.PeerRef{}) {
					t.Fatal("expired target authorized")
				}
				return nil
			}
			if err != nil || ref.Target != target || ref.DeliveryRevision != r.revision || ref.DeviceRevision != b.Revision {
				t.Fatal("missing live peer")
			}
			ip, err := awgdevices.ResolveConfirmedPeer(s.f.ctx, tx, ref)
			if err != nil || ip != b.PeerIP {
				t.Fatal("wrong live peer")
			}
			return nil
		})
		if err != nil {
			t.Fatal("peer check transaction")
		}
	}
	started := time.Now()
	deadline := time.Unix(end, 0)
	if remaining := deadline.Sub(started); remaining < 40*time.Second || remaining > 120*time.Second {
		t.Fatal("outage deadline outside expected range")
	}
	if link.relay.setOffline(true) != 0 {
		t.Fatal("previous relay rejection")
	}
	checkDisconnected := func(want int) {
		t.Helper()
		if _, err := s.agent.transport.CheckAWGDeviceLease(s.f.ctx, target.NodeID, s.endpoint.ProfileID, target.BindingID, r.digest); err == nil || link.relay.setOffline(true) != want {
			t.Fatal("relay did not cut the connection")
		}
	}
	checkDisconnected(1)
	assertPeer(true)
	probe("lease-isolated", end, b)
	// Compare clocks only within this outage. Include both the last-live
	// wait and the wait for both cutoffs, excluding setup and teardown.
	var peak time.Duration
	wait := func(at time.Time, both bool) {
		t.Helper()
		// The kernel uses the earlier deadline. Test a live control before
		// either clock expires. Python independently probes the first cutoff.
		// Only test expired DB decisions once both clocks have passed.
		monoTarget := started.Add(at.Sub(started))
		for {
			now := time.Now()
			wall, mono := now.Sub(at), now.Sub(monoTarget)
			peak = max(peak, (wall - mono).Abs())
			delta := max(wall, mono)
			if both {
				delta = min(wall, mono)
			}
			if delta > 2*time.Second || wall-mono > 5*time.Second || mono-wall > 5*time.Second {
				t.Fatalf("late lease probe wall-ms=%d mono-ms=%d", wall.Milliseconds(), mono.Milliseconds())
			}
			if delta >= 0 {
				if both {
					t.Logf("AWG outage clock remaining_ns=%d wall_ns=%d mono_ns=%d peak_ns=%d", deadline.Sub(started), wall, mono, peak)
				}
				return
			}
			timer := time.NewTimer(min(-delta, 100*time.Millisecond))
			select {
			case <-s.f.ctx.Done():
				timer.Stop()
				t.Fatal("outage fixture timed out")
			case <-timer.C:
			}
		}
	}
	wait(deadline.Add(-10*time.Second), false)
	assertPeer(true)
	probe("lease-last-live", end, b)
	if !time.Now().Before(deadline) {
		t.Fatal("missed live window")
	}
	wait(deadline.Add(250*time.Millisecond), true)
	probe("lease-expired", end, b)
	assertPeer(false)
	checkDisconnected(2)
	if snapshot() != initial || link.relay.setOffline(false) != 2 {
		t.Fatal("scheduler advanced while disconnected")
	}
	// Exercise the authenticated owner endpoint with a new request before the
	// expired roster has been withdrawn. It must not export parameters or issue.
	s.call(t, s.request(b), s.pki.panel, http.StatusConflict, 0)
	link.repeat(t, s.f.ctx, raw, http.StatusBadRequest)
	cmd.ExpiresAt = time.Now().Unix() + 60
	later, err := json.Marshal(cmd)
	if err != nil {
		t.Fatal("encode same revision with later deadline")
	}
	link.repeat(t, s.f.ctx, later, http.StatusConflict)
	probe("lease-replayed", end, b)
	assertPeer(false)
	if snapshot() != initial {
		t.Fatal("late command changed panel state")
	}
}

// Reuse the isolated panel identity to exercise wire-level refusals.
// The normal panel transport will not send an expired request.
func (l leaseTestLink) repeat(t *testing.T, ctx context.Context, raw []byte, want int) {
	roots := x509.NewCertPool()
	roots.AddCert(l.pki.ca.cert)
	client := (ownerProcess{roots: roots}).connect(t, &l.pki.panel)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://"+l.relay.ln.Addr().String()+wire.AWGDeviceLeasePath, bytes.NewReader(raw))
	if err != nil {
		t.Fatal("encode replay request")
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal("authenticated replay failed")
	}
	if resp.Body.Close() != nil || resp.StatusCode != want {
		t.Fatalf("replay status=%d wanted=%d", resp.StatusCode, want)
	}
}
