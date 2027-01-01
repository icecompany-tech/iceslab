package parity_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/google/uuid"
	panelapp "github.com/icecompany-tech/iceslab/apps/panel/internal/app"
	fleet "github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/contract"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/awgports"
	"github.com/jackc/pgx/v5/pgconn"
)

// The mailbox is confined to this test. The observer and peer return the
// two payloads received on the actual sockets, not an activation flag.
func kernelObserver(t *testing.T, dir, proto string, after func()) awgports.Observer {
	return func(ctx context.Context, c awgports.PortChallenge) ([]awgports.PortObservation, error) {
		t.Helper()
		if c.Transport != proto || len(c.Ports) != 2 || c.Nonce == uuid.Nil {
			t.Fatal("observer request")
		}
		raw, e := json.Marshal(c)
		if e != nil {
			t.Fatal("encode probe")
		}
		file := func(ext string) string { return filepath.Join(dir, proto+"."+ext) }
		writeE4BridgeFile(t, file("probe"), string(raw))
		writeE4BridgeMarker(t, file("sent"))
		waitE4BridgeMarker(t, file("observed"))
		st, err := os.Lstat(file("reply"))
		if err != nil || st.Mode() != 0600 || st.Size() < 1 || st.Size() > 4096 {
			t.Fatal("unsafe probe response")
		}
		data, err := os.ReadFile(file("reply"))
		if err != nil || int64(len(data)) != st.Size() {
			t.Fatal("read probe response")
		}
		var obs []awgports.PortObservation
		d := json.NewDecoder(bytes.NewReader(data))
		d.DisallowUnknownFields()
		if d.Decode(&obs) != nil || d.Decode(new(any)) != io.EOF || len(obs) != 2 {
			t.Fatal("decode response")
		}
		if after != nil {
			after()
		}
		return obs, ctx.Err()
	}
}

func checkKernelActivation(t *testing.T, f productAccessOperator, dir string, pub awgports.Publication, device, tcp, udp uuid.UUID, withdraw func(int)) {
	t.Helper()
	// The anchor alone cannot turn an applying reservation into a live one.
	if _, err := f.pool.Exec(f.ctx, "UPDATE panel.awg_port_reservations SET phase='active',revision=3 WHERE id=$1", tcp); err == nil || !hasActivationState(err, "55000") {
		t.Fatal("missing probe accepted")
	}
	lost := os.Getenv("ICESLAB_E4_PORT_LOSS") == "1"
	var witness <-chan bool
	if lost {
		witness = watchActivationUpdate(t, f, dir, tcp)
	}
	result, err := panelapp.ConfirmAWGPortActivation(f.ctx, f.pool, device, tcp, kernelObserver(t, dir, "tcp", nil))
	var marker uuid.UUID
	var digest []byte
	if lost {
		if !<-witness {
			t.Fatal("activation UPDATE not witnessed before kernel denial")
		}
		var retained bool
		if !errors.Is(err, fleet.ErrAgentUnconfirmed) || result != (awgports.Status{}) || f.pool.QueryRow(f.ctx, "SELECT phase='applying' AND revision=2 AND activation_nonce IS NULL AND activation_sha256 IS NULL FROM panel.awg_port_reservations WHERE id=$1", tcp).Scan(&retained) != nil || !retained {
			t.Fatal("missing rollback after permit loss")
		}
	} else {
		if err != nil || result != (awgports.Status{Version: 3, Status: "active"}) {
			t.Fatal("tcp activation")
		}

		if f.pool.QueryRow(f.ctx, "SELECT activation_nonce,activation_sha256 FROM panel.awg_port_reservations WHERE id=$1 AND phase='active' AND revision=3", tcp).Scan(&marker, &digest) != nil || marker == uuid.Nil || len(digest) != 32 || [32]byte(digest) == [32]byte{} {
			t.Fatal("activation not durable")
		}
		if _, err := f.pool.Exec(f.ctx, "UPDATE panel.awg_port_reservations SET activation_nonce=NULL,phase='withdrawing',revision=4 WHERE id=$1", tcp); !hasActivationState(err, "23514") {
			t.Fatal("mutable activation")
		}
		if _, err := panelapp.ConfirmAWGPortActivation(f.ctx, f.pool, device, tcp, func(context.Context, awgports.PortChallenge) ([]awgports.PortObservation, error) {
			t.Fatal("unexpected replay probe")
			return nil, nil
		}); !errors.Is(err, awgports.ErrChanged) {
			t.Fatal("activation replay")
		}
		checkRouterPortExport(t, f, pub, withdraw)
	}
	if lost {
		withdraw(0)
	}
	// Revoke UDP after the packets arrived but before the observer returned.
	// The pinned permit is still live. No network transaction may hold the row.
	result, err = panelapp.ConfirmAWGPortActivation(f.ctx, f.pool, device, udp, kernelObserver(t, dir, "udp", func() { withdraw(1) }))
	if !errors.Is(err, awgports.ErrChanged) || result != (awgports.Status{}) {
		t.Fatal("late UDP response")
	}
	var exact bool
	if lost {
		if f.pool.QueryRow(f.ctx, "SELECT count(*)=2 FROM panel.awg_port_reservations WHERE id IN ($1,$2) AND phase='withdrawing' AND revision=3 AND activation_nonce IS NULL AND activation_sha256 IS NULL", tcp, udp).Scan(&exact) != nil || !exact {
			t.Fatal("unexpected activation evidence")
		}
	} else if f.pool.QueryRow(f.ctx, "SELECT EXISTS(SELECT FROM panel.awg_port_reservations WHERE id=$1 AND phase='withdrawing' AND revision=4 AND activation_nonce=$2 AND activation_sha256=$3) AND EXISTS(SELECT FROM panel.awg_port_reservations WHERE id=$4 AND phase='withdrawing' AND revision=3 AND activation_nonce IS NULL AND activation_sha256 IS NULL)", tcp, marker, digest, udp).Scan(&exact) != nil || !exact {
		t.Fatal("withdrawal activation proofs")
	}
	writeE4BridgeMarker(t, filepath.Join(dir, "activation.checked"))
}

// This trigger exists only in the disposable test database. A sequence is
// nontransactional, so a second session can witness an uncommitted UPDATE
// while the node holds back the negative HTTP response.
func watchActivationUpdate(t *testing.T, f productAccessOperator, dir string, tcp uuid.UUID) <-chan bool {
	t.Helper()
	f.exec("CREATE SEQUENCE panel.e4_activation_witness")
	f.exec(`CREATE FUNCTION panel.e4_mark_activation() RETURNS trigger LANGUAGE plpgsql AS $$
 BEGIN
   PERFORM nextval('panel.e4_activation_witness');
   RETURN NEW;
 END; $$`)
	f.exec(`CREATE TRIGGER e4_activation_witness AFTER UPDATE ON panel.awg_port_reservations
 FOR EACH ROW WHEN (OLD.phase='applying' AND NEW.phase='active' AND NEW.transport='tcp')
 EXECUTE FUNCTION panel.e4_mark_activation()`)
	f.cleanup(func() {
		f.exec("DROP TRIGGER e4_activation_witness ON panel.awg_port_reservations")
		f.exec("DROP FUNCTION panel.e4_mark_activation()")
		f.exec("DROP SEQUENCE panel.e4_activation_witness")
	})
	done := make(chan bool, 1)
	go func() {
		ctx, cancel := context.WithTimeout(f.ctx, 6*time.Second)
		defer cancel()
		timer := time.NewTicker(5 * time.Millisecond)
		defer timer.Stop()
		for {
			select {
			case <-ctx.Done():
				done <- false
				return
			case <-timer.C:
			}
			st, err := os.Lstat(filepath.Join(dir, "permit.denied"))
			if os.IsNotExist(err) {
				continue
			}
			if err != nil || st.Mode() != 0600 || st.Size() != 0 {
				done <- false
				return
			}
			var seen bool
			err = f.pool.QueryRow(ctx, `SELECT is_called AND last_value=1 AND EXISTS(
      SELECT FROM panel.awg_port_reservations WHERE id=$1 AND phase='applying' AND revision=2 AND activation_nonce IS NULL)
      FROM panel.e4_activation_witness`, tcp).Scan(&seen)
			if err != nil || !seen {
				done <- false
				return
			}
			fd, err := os.OpenFile(filepath.Join(dir, "permit.pending"), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
			done <- err == nil && fd.Close() == nil
			return
		}
	}()
	return done
}

func hasActivationState(err error, want string) bool {
	var pg *pgconn.PgError
	return errors.As(err, &pg) && pg.Code == want
}
