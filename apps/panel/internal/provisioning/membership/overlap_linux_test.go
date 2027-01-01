package membership

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"os"
	"os/signal"
	"strconv"
	"syscall"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"
)

// Hold only the return to River. nodeWorker.Work has already released the
// delivery locks and recorded the result, but the job is still running.
type overlapWorker struct{ *nodeWorker }

func (w overlapWorker) Work(ctx context.Context, job *river.Job[NodeChange]) error {
	err := w.nodeWorker.Work(ctx, job)
	var snooze *river.JobSnoozeError
	if !errors.As(err, &snooze) || snooze.Duration != time.Minute {
		return err
	}
	id := strconv.FormatInt(job.ID, 10)
	if claim := os.Rename("overlap.arm", "overlap.running-"+id); claim != nil {
		if os.IsNotExist(claim) {
			return err
		}
		return errors.New("cannot claim overlap barrier")
	}
	tick := time.NewTicker(20 * time.Millisecond)
	defer tick.Stop()
	limit := time.NewTimer(20 * time.Second)
	defer limit.Stop()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-limit.C:
			return errors.New("overlap barrier expired")
		case <-tick.C:
			if _, ready := os.Stat("overlap.release-" + id); ready == nil {
				return err
			}
		}
	}
}

func TestMembershipOverlapWorker(t *testing.T) {
	if os.Getenv("ICESLAB_I1_OVERLAP") != "1" {
		t.Skip("requires isolated --xray-overlap")
	}
	parent := os.Getenv("I1_PARENT_NET")
	ns, err := os.Readlink("/proc/self/ns/net")
	ifaces, listErr := net.Interfaces()
	if os.Geteuid() == 0 || err != nil || parent == "" || parent == ns || listErr != nil ||
		len(ifaces) != 1 || ifaces[0].Name != "lo" {
		t.Fatal("expected private loopback")
	}
	port, err := strconv.ParseUint(os.Getenv("I1_PG_PORT"), 10, 16)
	if err != nil || port == 0 {
		t.Fatal("invalid stand port")
	}
	ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGTERM)
	defer cancel()
	pool, err := pgxpool.New(ctx, "postgres://127.0.0.1:"+strconv.FormatUint(port, 10)+"/iceslab_i1_test?sslmode=disable")
	if err != nil {
		t.Fatal("stand pool")
	}
	defer pool.Close()
	logger := slog.New(slog.DiscardHandler)
	if err := runMemberships(ctx, pool, logger, overlapWorker{&nodeWorker{pool: pool, logger: logger}}); err != nil {
		t.Fatal("stand worker")
	}
}
