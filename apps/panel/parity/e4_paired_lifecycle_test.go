package parity_test

import (
	"net/http"
	"testing"
	"time"

	panelapp "github.com/icecompany-tech/iceslab/apps/panel/internal/app"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/exitrights"
)

func checkPairedLifecycle(t *testing.T, f productAccessOperator, v *peerVLESS, awg *exitrights.Lease, local string, proofs func(bool, bool), subs func(bool)) {
	path := "/api/product-access/assignments/" + v.assignment.String() + "/personal-source"
	request := func(action string, version int64, seconds int) map[string]any {
		input := map[string]any{"action": action, "expectedVersion": version, "expectedLeaseVersion": v.lease.Version, "expectedAWGLeaseVersion": awg.Version}
		if seconds != 0 {
			input["extendSeconds"] = seconds
		}
		return input
	}
	send := func(body map[string]any, want int) {
		t.Helper()
		got, result := f.request(t, true, http.MethodPut, path, body, f.origin)
		if got != want || (got == 200 && (mapInt64(result, "version") != body["expectedVersion"].(int64)+1 || mapString(result, "status") != "queued")) {
			t.Fatalf("pair transition status=%d expected=%d", got, want)
		}
	}
	check := func(state string) {
		t.Helper()
		for _, l := range []exitrights.Lease{v.lease, *awg} {
			var ok bool
			if err := f.pool.QueryRow(f.ctx, `SELECT EXISTS(SELECT FROM panel.exit_leases l
   WHERE id=$1 AND version=$2 AND state=$3 AND expires_at=$4 AND host(public_ip)=$5
   AND EXISTS(SELECT FROM panel.exit_lease_node_locks n WHERE n.lease_id=l.id)
   AND (SELECT count(*) FROM panel.exit_lease_receipts r WHERE r.lease_id=l.id)=2)`, l.ID, int64(l.Version), state, l.ExpiresAt, l.PublicIP).Scan(&ok); err != nil || !ok {
				t.Fatal("paired reservation or receipts changed")
			}
		}
	}
	bad := request("pausePair", 2, 0)
	bad["expectedAWGLeaseVersion"] = awg.Version + 1
	send(bad, 409)
	bad = request("pausePair", 2, 0)
	bad["expectedLeaseVersion"] = v.lease.Version + 1
	send(bad, 409)
	valid := request("pausePair", 2, 0)
	if status, _ := f.request(t, false, http.MethodPut, path, valid, f.origin); status != 401 {
		t.Fatalf("anonymous pair pause status=%d", status)
	}
	if status, _ := f.request(t, true, http.MethodPut, path, valid, "https://invalid.example"); status != 403 {
		t.Fatalf("foreign pair pause status=%d", status)
	}
	send(request("pausePair", 2, 1), 400)
	send(request("renewPausedPair", 2, 30), 409)
	check("active")
	subs(true)
	pause := request("pausePair", 2, 0)
	send(pause, 200)
	v.lease.Version++
	awg.Version++
	send(pause, 409)
	check("paused")
	proofs(false, false)
	subs(false)
	send(request("resumePair", 3, 0), 409) // prior source still acknowledged
	agent := &e4PersonalDeliveryAgent{}
	if err := panelapp.ReconcilePersonalSources(f.ctx, f.pool, agent); err != nil || len(agent.grants) != 0 || len(agent.removals) != 1 || agent.removals[0].revision <= v.revision || agent.removals[0].nodeID != v.fixture.node || agent.removals[0].userID != v.fixture.userA.String() {
		t.Fatal("missing paired pause withdrawal")
	}
	send(request("renewPausedPair", 3, -1), 400)
	renew := request("renewPausedPair", 3, 120)
	send(renew, 200)
	for _, l := range []*exitrights.Lease{&v.lease, awg} {
		l.Version++
		l.ExpiresAt = l.ExpiresAt.Add(120 * time.Second)
	}
	send(renew, 409)
	check("paused")
	proofs(false, false)
	subs(false)
	resume := request("resumePair", 4, 0)
	// Fail after the tentative lease and assignment writes. No half of
	// the pair may survive if this binding lost its delivery capability.
	f.exec("UPDATE nodes SET cores=cores-'personalSourceV1' WHERE id=$1", v.fixture.node)
	send(resume, 409)
	check("paused")
	subs(false)
	f.exec(`UPDATE nodes SET cores=cores || '{"personalSourceV1":true}'::jsonb WHERE id=$1`, v.fixture.node)
	send(resume, 200)
	v.lease.Version++
	awg.Version++
	send(resume, 409)
	check("active")
	proofs(true, true)
	subs(false)
	v.confirm(t, f, local)
	if v.revision <= agent.removals[0].revision {
		t.Fatal("resume replayed stale source receipt")
	}
	subs(true)
}
