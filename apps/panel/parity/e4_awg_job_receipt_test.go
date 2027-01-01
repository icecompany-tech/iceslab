package parity_test

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"
)

// Disposable database only. Record the running scheduler attempt in the
// transaction that accepts the ACK. A rolled-back delivery leaves no evidence.
// No owner secrets, peer addresses, keys or device list are copied.
func (s ownerSimulator) watchAWGJobReceipts() {
	f := s.f
	f.exec(`CREATE TABLE panel.e4_awg_job_receipts (
 job_id bigint NOT NULL, binding_id uuid NOT NULL, owner_id uuid NOT NULL,
 node_id uuid NOT NULL, profile_id uuid NOT NULL, revision bigint NOT NULL,
 lease_attempt bigint NOT NULL, phase text NOT NULL, touched_at timestamptz NOT NULL)`)
	f.exec(`CREATE FUNCTION panel.e4_awg_capture_job() RETURNS trigger LANGUAGE plpgsql AS $$
 BEGIN
   INSERT INTO panel.e4_awg_job_receipts
   SELECT CASE WHEN count(*)=1 THEN min(id) ELSE 0 END,
          NEW.binding_id,NEW.owner_id,NEW.node_id,NEW.profile_id,NEW.revision,
          NEW.lease_attempt,NEW.phase,NEW.touched_at
     FROM panel_scheduler.river_job
    WHERE kind='awg_devices_reconcile' AND queue=kind AND state='running'
      AND attempt=1 AND max_attempts=1 AND args='{}'::jsonb
      AND attempted_at IS NOT NULL AND finalized_at IS NULL;
   RETURN NEW;
 END; $$`)
	f.exec(`CREATE TRIGGER e4_awg_job_receipt AFTER UPDATE ON panel.awg_deliveries
 FOR EACH ROW WHEN ((OLD.phase='applying' AND NEW.phase='active')
                 OR (OLD.phase='withdrawing' AND NEW.phase='withdrawn'))
 EXECUTE FUNCTION panel.e4_awg_capture_job()`)
	f.cleanup(func() {
		f.exec("DROP TRIGGER e4_awg_job_receipt ON panel.awg_deliveries")
		f.exec("DROP FUNCTION panel.e4_awg_capture_job()")
		f.exec("DROP TABLE panel.e4_awg_job_receipts")
	})
}

type awgJobReader interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}

type awgJobMatch struct {
	id, receipts, failures int64
}

func (m awgJobMatch) invalid() bool { return m.receipts > 1 || m.failures != 0 }

// touched_at is copied verbatim from the same row version. Do not order
// timestamps across processes: wall time can step back during the RPC.
func (s ownerSimulator) matchAWGJob(ctx context.Context, db awgJobReader, revision, after int64) (awgJobMatch, error) {
	var m awgJobMatch
	err := db.QueryRow(ctx, `WITH jobs AS (
 SELECT id,state,queue,kind,attempt,max_attempts,attempted_at,finalized_at,args
 FROM panel_scheduler.river_job WHERE kind='awg_devices_reconcile' AND id>$1
 ), receipts AS (
 SELECT r.job_id FROM panel.e4_awg_job_receipts r
 JOIN panel.awg_deliveries d USING(binding_id,owner_id,node_id,profile_id,revision,lease_attempt,phase,touched_at)
 WHERE d.binding_id=$2 AND d.owner_id=$3 AND d.revision=$4 AND d.node_id=$5 AND d.profile_id=$6
   AND d.phase IN ('active','withdrawn')
 )
 SELECT COALESCE(max(j.id) FILTER(WHERE j.state='completed' AND j.queue=j.kind
       AND j.attempt=1 AND j.max_attempts=1 AND j.args='{}'::jsonb
       AND j.attempted_at IS NOT NULL AND j.finalized_at IS NOT NULL),0),
       count(*), (SELECT count(*) FROM jobs WHERE state IN ('discarded','cancelled','retryable'))
          + count(*) FILTER(WHERE r.job_id=0)
 FROM receipts r LEFT JOIN jobs j ON j.id=r.job_id`,
		after, s.endpoint.Target.BindingID, s.ownerID, revision, s.endpoint.Target.NodeID, s.endpoint.ProfileID).
		Scan(&m.id, &m.receipts, &m.failures)
	return m, err
}

// Only completed test jobs are touched, in a transaction that never commits.
// Make the obsolete wall-clock predicate select exactly the wrong job.
func (s ownerSimulator) checkAWGJobIdentity(t *testing.T, revision, prior, current int64) {
	t.Helper()
	ctx := s.f.ctx
	tx, err := s.f.pool.Begin(ctx)
	if err != nil {
		t.Fatal("open scheduler receipt control")
	}
	defer tx.Rollback(ctx)
	cmd, err := tx.Exec(ctx, `UPDATE panel_scheduler.river_job j SET
   attempted_at=d.touched_at + CASE WHEN j.id=$1 THEN -interval '1 second' ELSE interval '2 seconds' END,
   finalized_at=d.touched_at + CASE WHEN j.id=$1 THEN interval '1 second' ELSE interval '3 seconds' END
 FROM panel.awg_deliveries d WHERE j.id IN ($1,$2) AND j.kind='awg_devices_reconcile'
 AND j.state='completed' AND d.binding_id=$3 AND d.owner_id=$4 AND d.revision=$5`,
		prior, current, s.endpoint.Target.BindingID, s.ownerID, revision)
	if err != nil || cmd.RowsAffected() != 2 {
		t.Fatal("set isolated scheduler clock control")
	}
	var old int64
	err = tx.QueryRow(ctx, `SELECT CASE WHEN count(*)=1 THEN max(j.id) ELSE 0 END FROM panel_scheduler.river_job j
 JOIN panel.awg_deliveries d ON d.touched_at BETWEEN j.attempted_at AND j.finalized_at
 WHERE j.id IN ($1,$2) AND d.binding_id=$3 AND d.owner_id=$4 AND d.revision=$5`,
		prior, current, s.endpoint.Target.BindingID, s.ownerID, revision).Scan(&old)
	if err != nil || old != prior {
		t.Fatal("scheduler clock control did not select stale job")
	}
	check := func(after int64, want awgJobMatch) {
		t.Helper()
		m, e := s.matchAWGJob(ctx, tx, revision, after)
		if e != nil || m != want || m.invalid() != (want.receipts > 1) {
			t.Fatal("scheduler receipt control mismatch")
		}
	}
	check(0, awgJobMatch{id: current, receipts: 1})
	check(current, awgJobMatch{receipts: 1})
	cmd, err = tx.Exec(ctx, `INSERT INTO panel.e4_awg_job_receipts
 SELECT * FROM panel.e4_awg_job_receipts WHERE job_id=$1 AND revision=$2 AND binding_id=$3 AND owner_id=$4`, current, revision, s.endpoint.Target.BindingID, s.ownerID)
	if err != nil || cmd.RowsAffected() != 1 {
		t.Fatal("duplicate scheduler receipt control")
	}
	check(0, awgJobMatch{id: current, receipts: 2})
	cmd, err = tx.Exec(ctx, `DELETE FROM panel.e4_awg_job_receipts WHERE job_id=$1 AND revision=$2 AND binding_id=$3 AND owner_id=$4`, current, revision, s.endpoint.Target.BindingID, s.ownerID)
	if err != nil || cmd.RowsAffected() != 2 {
		t.Fatal("missing scheduler receipt control")
	}
	check(0, awgJobMatch{})
	if tx.Rollback(ctx) != nil || s.removalJob(t, ctx, revision, prior) != current {
		t.Fatal("restore scheduler receipt control")
	}
}
