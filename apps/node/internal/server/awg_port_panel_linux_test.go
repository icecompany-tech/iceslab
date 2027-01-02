package server

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/node/internal/awgports"
	"github.com/icecompany-tech/iceslab/apps/node/internal/nativegre"
)

// Real operator -> PG -> mTLS -> kernel receipts in the isolated veth lab.
// No fixtureCleanup or synthetic observation is registered here.
func TestAWGPortPanelKernel(t *testing.T) {
	dir := os.Getenv("ICESLAB_E4_PORT_BRIDGE")
	if dir == "" || os.Getenv("ICESLAB_AWGPORTS_DNAT_SMOKE") != "1" || os.Getenv("ICESLAB_DNAT_MODE") != "handover" {
		t.Skip("requires panel DNAT lab")
	}
	requireKernelReceiptTopology(t)
	d := personalBridgeDir(dir)
	install := os.Getenv("ICESLAB_E4_PORT_INSTALL") == "1"
	scheduled := os.Getenv("ICESLAB_E4_PORT_SCHEDULED") == "1"
	perTransport := 4
	if scheduled {
		if !install {
			t.Fatal("missing scheduled installer")
		}
		perTransport = 2
	}
	var issued [2]portLabDispatch
	if install {
		issued[0].Generation = uuid.MustParse(bridgeUUID(t, string(d.read(t, "port.generation"))))
		issued[1].Generation = issued[0].Generation
	} else {
		for i, proto := range []string{"tcp", "udp"} {
			if json.Unmarshal(d.read(t, proto+".plan"), &issued[i]) != nil || issued[i].Request.ID == uuid.Nil {
				t.Fatal("missing dispatch")
			}
		}
		if issued[0].Generation != issued[1].Generation || issued[0].Installation == issued[1].Installation {
			t.Fatal("installation mismatch")
		}

	}
	bin, e := os.Executable()
	if e != nil {
		t.Fatal("private executable")
	}
	pld, _ := shutdownTLS(t)
	pld.NodeID = bridgeUUID(t, string(d.read(t, "port.exit")))
	cfg := Config{Payload: pld, Logger: slog.New(slog.DiscardHandler)}
	config := d.serverTLS(t, &Server{cfg: cfg})
	t.Setenv("NODE_AWG_PORT_RECEIPT_DIR", filepath.Dir(bin))
	t.Setenv("NODE_AWG_PORT_GENERATION", issued[0].Generation.String())
	t.Setenv("NODE_AWG_PORT_NFT_SHA256", os.Getenv("ICESLAB_DNAT_NFT_SHA256"))
	remote := os.Getenv("ICESLAB_E4_PORT_WITHDRAW") == "1"
	if remote {
		if os.Getenv("ICESLAB_E4_PORT_ROUTER") != "1" {
			t.Fatal("missing router")
		}
		t.Setenv("NODE_AWG_PORT_WITHDRAW", "1")
	}
	if ConfigurePortCleanup(&cfg, os.LookupEnv) != nil || cfg.AWGPortCleanup == nil || cfg.AWGPortPermit == nil || (cfg.AWGPortWithdraw != nil) != remote {
		t.Fatal("kernel reader startup")
	}
	var lookup nativegre.AWGPortLookup
	var outage portLookupOutage
	disconnect := os.Getenv("ICESLAB_E4_PORT_SESSION_LOSS") == "1"
	urgent := os.Getenv("ICESLAB_E4_PORT_URGENT") == "1"
	missed := os.Getenv("ICESLAB_E4_PORT_MISSED") == "1"
	var lostClose portWithdrawalQuery
	interruptOpen := os.Getenv("ICESLAB_E4_PORT_OPEN_LOSS") == "1"
	var after int32
	switch os.Getenv("ICESLAB_E4_PORT_SESSION_AFTER") {
	case "":
	case "1":
		after = 1
	case "2":
		after = 2
	case "3":
		after = 3
	case "4":
		after = 4
	case "5":
		after = 5
	case "6":
		after = 6
	default:
		t.Fatal("unexpected session barrier")
	}
	if interruptOpen && (after != 6 || !scheduled || !disconnect) {
		t.Fatal("invalid OPEN barrier")
	}
	closedResponse := after == 4 || after == 6 && !interruptOpen
	if after != 0 && !disconnect {
		t.Fatal("session barrier without disconnect")
	}
	if scheduled {
		cfg.Certs, e = (&Server{cfg: cfg}).certs()
		if e != nil {
			t.Fatal("exit certificate store")
		}
		address := filepath.Join(dir, "lookup-cli.sock")
		live, err := lookupForExit(&cfg, address, string(d.read(t, "lookup-cli.sha")))
		if err != nil {
			t.Fatal("standalone panel lookup configuration")
		}
		raw, err := hex.DecodeString(string(d.read(t, "lookup.sha")))
		if err != nil || len(raw) != 32 {
			t.Fatal("reference lookup pin")
		}
		reference, err := nativegre.NewAWGPortLookup(uuid.MustParse(pld.NodeID), issued[0].Generation, "127.0.0.1", [32]byte(raw), config.ClientCAs, config.Certificates[0], func(ctx context.Context) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", filepath.Join(dir, "lookup.sock"))
		})
		if err != nil {
			t.Fatal("reference setup")
		}
		// Only the CLI can provide the grant. The reference is an additional
		// assertion against the panel ledger, never a fallback for an outage.
		lookup = func(ctx context.Context, key awgports.ReservationRef) (nativegre.AWGPortGrant, error) {
			prepared := outage.prepared.Load()
			cut := prepared != nil && after > 0 && !outage.refused.Load() && prepared.Reservation == key.ID && prepared.Version == key.Version
			if cut && after == 1 && outage.verified.Load() == 1 {
				d.signal(t, "session.before-submit")
				d.wait(t, "session.blocked", time.Second)
			}
			if cut && (after == 2 || after == 3 || after == 5) && outage.verified.Load() == after {
				d.signal(t, "session.submitted")
				d.wait(t, "session.pending-closed", time.Second)
			}
			got, err := live(ctx, key)
			want, other := reference(ctx, key)
			if cut && err == nil && other == nil && got == want && got.MatchesInstall(*prepared) && ctx.Err() == nil && outage.verified.Add(1) == after {
				// Both pinned lookups already answered. Lose the issuing session
				// before returning this still-valid observation to the claim.
				d.signal(t, "session.verified")
				if !interruptOpen {
					d.signal(t, "session.arm")
					d.wait(t, "session.gone", time.Second)
				}
			}
			// After the last positive response of a closed phase the only
			// later denial belongs to withdrawal, not to an install lookup.
			if !(closedResponse && outage.verified.Load() == after) && outage.expected(ctx, key, got, want, err, other) {
				return got, err
			}
			if got != want || err != other || (err != nil && err != nativegre.ErrPortLookupDenied) {
				t.Error("CLI and reference disagree or lookup unavailable")
				return nativegre.AWGPortGrant{}, nativegre.ErrNativeGREUnready
			}
			return got, err
		}
	}
	claim := func(ctx context.Context, q awgports.InstallCommand) (*awgports.PortClaim, error) {
		return portFixtureClaim(ctx, q, lookup)
	}
	if install && (!remote || attachPortInstallation(&cfg, claim) != nil) {
		t.Fatal("installer startup")
	}
	srv, e := New(cfg)
	if e != nil {
		t.Fatal("server config")
	}
	ln, e := net.Listen("unix", filepath.Join(dir, "exit.sock"))
	if e != nil {
		t.Fatal("private listener")
	}
	routes := srv.routes()
	var mu sync.Mutex
	var codes, permits, withdrawals, installs, recovery []int
	staged := map[uuid.UUID]awgports.InstallCommand{}
	committed := map[uuid.UUID]bool{}
	confirmed := map[uuid.UUID]awgports.InstallCommand{}
	opened := map[uuid.UUID]bool{}
	var uncertain [2]awgports.InstallCommand
	router := os.Getenv("ICESLAB_E4_PORT_ROUTER") == "1"
	activate := os.Getenv("ICESLAB_E4_PORT_ACTIVATE") == "1"
	lost := os.Getenv("ICESLAB_E4_PORT_LOSS") == "1"
	exportLoss := os.Getenv("ICESLAB_E4_PORT_EXPORT_LOSS") == "1"
	seen := map[uuid.UUID]bool{}
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		data, err := io.ReadAll(io.LimitReader(r.Body, 2049))
		if install && (r.URL.Path == portCommitPath || r.URL.Path == portOpenPath) {
			opening := r.URL.Path == portOpenPath
			var q awgports.InstallCommand
			if err != nil || json.Unmarshal(data, &q) != nil {
				t.Error("commit body")
				w.WriteHeader(400)
				return
			}
			mu.Lock()
			arm, ok := staged[q.CommitOf]
			normalized := q
			normalized.Nonce = q.CommitOf
			normalized.CommitOf = uuid.Nil
			valid := ok && arm == normalized && !committed[q.CommitOf] && q.OpenOf == uuid.Nil
			cutOpen := false
			if opening {
				prior, exists := confirmed[q.OpenOf]
				normalized = q
				normalized.Nonce, normalized.OpenOf = q.OpenOf, uuid.Nil
				valid = exists && normalized == prior && !opened[q.OpenOf]
				if o := outage.prepared.Load(); o != nil && o.Installation == q.Installation {
					cutOpen = interruptOpen
					valid = valid && cutOpen && outage.verified.Load() == 6 && !outage.refused.Load()
				}
			}
			if !valid || q.Nonce == uuid.Nil || seen[q.Nonce] || time.Now().UnixMilli() >= q.ArmBeforeMS {
				mu.Unlock()
				t.Error("unexpected commit")
				w.WriteHeader(409)
				return
			}
			seen[q.Nonce] = true
			if opening {
				opened[q.OpenOf] = true
			} else {
				committed[q.CommitOf] = true
			}
			drop := opening && q.Installation == uncertain[1].Installation
			mu.Unlock()
			var arrived, disconnected, submitted int64
			if cutOpen {
				arrived = q.ArmBeforeMS - time.Now().UnixMilli()
				// Both closed stages have returned. Stop only the writer of
				// this in-flight OPEN before the installed handler runs.
				d.signal(t, "session.open-arrived")
				d.signal(t, "session.arm")
				d.wait(t, "session.gone", time.Second)
				disconnected = q.ArmBeforeMS - time.Now().UnixMilli()
				d.signal(t, "session.submitted")
				d.wait(t, "session.pending-closed", time.Second)
				submitted = q.ArmBeforeMS - time.Now().UnixMilli()
			}
			r.Body = io.NopCloser(bytes.NewReader(data))
			rec := httptest.NewRecorder()
			routes.ServeHTTP(rec, r)
			left := q.ArmBeforeMS - time.Now().UnixMilli()
			if !opening && rec.Code == 200 {
				mu.Lock()
				confirmed[q.Nonce] = q
				mu.Unlock()
			}
			if prepared := outage.prepared.Load(); cutOpen {
				if rec.Code == 200 {
					d.signal(t, "session.open")
				}
				d.signal(t, fmt.Sprintf("open-ms.%d.%d.%d.%d", arrived, disconnected, submitted, left))
				d.signal(t, "session.returned")
				if rec.Code != 409 || rec.Body.Len() != 0 || !outage.refused.Load() || outage.verified.Load() != 6 || time.Now().UnixMilli() >= q.ArmBeforeMS {
					d.signal(t, fmt.Sprintf("open-error.%d.%t.%d.%t", rec.Code, outage.refused.Load(), outage.verified.Load(), time.Now().UnixMilli() >= q.ArmBeforeMS))
					t.Errorf("unexpected interrupted OPEN status %d", rec.Code)
				} else {
					d.signal(t, "session.refused")
					d.wait(t, "session.sealed", time.Second)
				}
			} else if after == 6 && !interruptOpen && prepared != nil && q.Installation == prepared.Installation {
				if rec.Code != 200 || outage.verified.Load() != 6 || outage.refused.Load() || time.Now().UnixMilli() >= q.ArmBeforeMS {
					t.Errorf("final authority response %d", rec.Code)
				}
				d.signal(t, "session.submitted")
				d.wait(t, "session.pending-closed", time.Second)
				d.signal(t, "session.returned")
				d.signal(t, "session.ready-closed")
				d.wait(t, "session.sealed", time.Second)
			} else if after == 5 && prepared != nil && q.Installation == prepared.Installation {
				d.signal(t, "session.returned")
				if rec.Code != 409 || rec.Body.Len() != 0 || !outage.refused.Load() || outage.verified.Load() != 5 || time.Now().UnixMilli() >= q.ArmBeforeMS {
					t.Errorf("unexpected interrupted commit status %d", rec.Code)
				} else {
					d.signal(t, "session.refused")
					d.wait(t, "session.sealed", time.Second)
				}
			} else if rec.Code != 200 {
				t.Errorf("commit status %d", rec.Code)
			}
			if drop {
				if urgent && rec.Code != 200 {
					d.signal(t, fmt.Sprintf("urgent-error.%d.%d", rec.Code, left))
				}
				if urgent && rec.Code == 200 {
					d.signal(t, "urgent.open")
					d.wait(t, "urgent.observed", time.Second)
				}
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			for k, v := range rec.Header() {
				w.Header()[k] = v
			}
			w.WriteHeader(rec.Code)
			_, _ = w.Write(rec.Body.Bytes())
			return
		}
		if install && (r.URL.Path == portPreparePath || r.URL.Path == portArmPath) {
			var q awgports.InstallCommand
			if err != nil || json.Unmarshal(data, &q) != nil {
				t.Error("command")
				w.WriteHeader(400)
				return
			}
			mu.Lock()
			beforeArm := !scheduled && len(installs) == 2
			mu.Unlock()
			if disconnect && after == 0 && r.URL.Path == portArmPath && outage.prepared.Load() != nil && !outage.refused.Load() {
				d.signal(t, "session.arm")
				d.wait(t, "session.gone", time.Second)
			}
			if beforeArm {
				d.signal(t, "arm.dispatched")
				d.wait(t, "arm.locked", time.Second)
			}
			r.Body = io.NopCloser(bytes.NewReader(data))
			rec := httptest.NewRecorder()
			routes.ServeHTTP(rec, r)
			mu.Lock()
			n := len(installs)
			if r.URL.Path == portArmPath && rec.Code == 200 {
				staged[q.Nonce] = q
			}
			// Commit is checked separately against the exact closed ARM.
			// Manual mode also sends a wrong intent and a replay.
			i := n / perTransport
			lostStart := 2 * perTransport
			if n >= lostStart && n <= lostStart+2 {
				j := 0
				if n != lostStart {
					j = 1
				}
				if seen[q.Nonce] || q.Generation != issued[0].Generation || q.Transport != "tcp" || (n == lostStart+2) != (r.URL.Path == portArmPath) || rec.Code != 200 {
					t.Error("lost reply stage")
				}
				if n == lostStart+2 {
					if q.Reservation != uncertain[j].Reservation || q.Installation != uncertain[j].Installation {
						t.Error("foreign lost arm")
					}
				} else {
					uncertain[j] = q
				}
				seen[q.Nonce] = true
				installs = append(installs, rec.Code)
				mu.Unlock()
				if n == lostStart {
					w.WriteHeader(http.StatusServiceUnavailable)
					return
				}
				for k, v := range rec.Header() {
					w.Header()[k] = v
				}
				w.WriteHeader(rec.Code)
				_, _ = w.Write(rec.Body.Bytes())
				return
			}
			last := lostStart + 3
			if scheduled {
				last += 2
				if n == last-2 || n == last-1 {
					arm := n == last-1
					if seen[q.Nonce] {
						t.Error("duplicate outage nonce")
					}
					seen[q.Nonce] = true
					if disconnect && arm && after == 4 {
						if rec.Code != 200 || outage.verified.Load() != 4 || outage.refused.Load() || time.Now().UnixMilli() >= q.ArmBeforeMS {
							t.Error("missing closed ARM acknowledgement")
						}
						d.signal(t, "session.submitted")
						d.wait(t, "session.pending-closed", time.Second)
						d.signal(t, "session.returned")
						d.signal(t, "session.ready-closed")
						d.wait(t, "session.sealed", time.Second)
					} else if disconnect && arm && after < 5 {
						d.signal(t, "session.returned")
						if rec.Code == 200 {
							d.signal(t, "session.open")
						}
						if rec.Code != 409 || !outage.refused.Load() || outage.verified.Load() != after || time.Now().UnixMilli() >= q.ArmBeforeMS {
							t.Errorf("disconnected ARM status=%d verified=%t", rec.Code, outage.refused.Load())
						} else {
							d.signal(t, "session.refused")
							// Expose no panel response until the independent kernel
							// observer has checked the same gate before cleanup.
							d.wait(t, "session.sealed", time.Second)
						}
					}
					outage.check(t, q, r.URL.Path, rec, issued[0].Generation, arm)
					installs = append(installs, rec.Code)
					mu.Unlock()
					if !arm {
						d.signal(t, "outage.staged")
						if disconnect {
							d.wait(t, "session.prepared", 2*time.Second)
						} else {
							d.wait(t, "outage.offline", 2*time.Second)
						}
					}
					for k, v := range rec.Header() {
						w.Header()[k] = v
					}
					w.WriteHeader(rec.Code)
					_, _ = w.Write(rec.Body.Bytes())
					return
				}
			}
			if n == last {
				i = 2
			}
			if n > last || seen[q.Nonce] || q.Nonce == uuid.Nil || q.Generation != issued[0].Generation ||
				(n%perTransport == 0 || n == last) != (r.URL.Path == portPreparePath) || q.Transport != []string{"tcp", "udp", "udp"}[i] {
				t.Error("unexpected install order")
			} else if i < 2 {
				if n%perTransport == 0 {
					issued[i].Installation = q.Installation
					issued[i].Request.ID = q.Reservation
				}
				if issued[i].Installation != q.Installation || issued[i].Request.ID != q.Reservation {
					t.Error("unexpected activation identity")
				}
			} else if q.Installation == issued[1].Installation || q.Reservation == issued[1].Request.ID {
				t.Error("stale replacement")
			}
			seen[q.Nonce] = true
			installs = append(installs, rec.Code)
			mu.Unlock()
			if scheduled && n < lostStart && n%perTransport == 0 && rec.Code == 200 {
				proto := []string{"tcp", "udp"}[i]
				d.signal(t, proto+".disabled")
				d.wait(t, proto+".checked", time.Second)
			}
			for k, v := range rec.Header() {
				w.Header()[k] = v
			}
			w.WriteHeader(rec.Code)
			_, _ = w.Write(rec.Body.Bytes())
			return
		}
		if install && (r.URL.Path == portWithdrawalPath || r.URL.Path == portCleanupPath) {
			var q portCleanupQuery
			if json.Unmarshal(data, &q) == nil && q.Withdrawal == 3 {
				mu.Lock()
				i := len(recovery)
				who := uncertain[0]
				if i >= 3 {
					who = uncertain[1]
				}
				limit := 5
				if scheduled {
					limit += 2
					if i >= 5 {
						prepared := outage.prepared.Load()
						if prepared == nil || (closedResponse && (outage.refused.Load() || outage.verified.Load() != after)) || (!closedResponse && !outage.refused.Load()) {
							t.Error("missing outage claim")
						} else {
							who = *prepared
						}
					}
				}
				if i >= limit || seen[q.Nonce] || q.Installation != who.Installation || q.Reservation != who.Reservation || q.Generation != who.Generation || (i == 1 || i == 3 || i == 5) != (r.URL.Path == portWithdrawalPath) {
					t.Error("wrong recovery")
				}
				seen[q.Nonce] = true
				if missed && i == 3 {
					// Fail at the relay, before the real exit handler. Require
					// the next request to match byte for byte except its nonce.
					var request portWithdrawalQuery
					decode := json.Unmarshal(data, &request)
					canonical, encode := json.Marshal(request)
					if err != nil || decode != nil || encode != nil || !bytes.Equal(canonical, data) ||
						q.Nonce == uuid.Nil || !validCleanupPin(request.Intent) || q.Scope != who.Scope ||
						q.Node != who.Node || r.Method != http.MethodPost || !pinnedPanelClient(r, srv.cfg.Payload.PanelClientFingerprint) {
						t.Error("invalid early withdrawal")
					}
					if lostClose.Nonce == uuid.Nil {
						lostClose = request
						mu.Unlock()
						d.signal(t, "urgent.missed")
						w.WriteHeader(http.StatusServiceUnavailable)
						return
					}
					request.Nonce = lostClose.Nonce
					if request != lostClose {
						t.Error("replacement withdrawal changed target")
					}
				}
				mu.Unlock()
				if missed && i == 3 && os.Getenv("ICESLAB_E4_PORT_WAKE") == "1" {
					// Verify the new job, original permit and retained slots
					// before letting the retry touch the exit.
					d.signal(t, "urgent.dispatch")
					d.wait(t, "urgent.dispatch.checked", time.Second)
				}
				if scheduled && i == 5 {
					if _, err := lookup(r.Context(), awgports.ReservationRef{ID: q.Reservation, Version: 2}); err != nativegre.ErrPortLookupDenied {
						t.Error("restarted service reopened outage reservation")
					}
				}
				r.Body = io.NopCloser(bytes.NewReader(data))
				rec := httptest.NewRecorder()
				routes.ServeHTTP(rec, r)
				mu.Lock()
				recovery = append(recovery, rec.Code)
				mu.Unlock()
				if urgent && i == 3 && rec.Code == 200 && r.URL.Path == portWithdrawalPath {
					d.signal(t, "urgent.closed")
					if !missed {
						w.WriteHeader(http.StatusServiceUnavailable)
						return
					}
					// Hold the successful withdrawal response while the
					// independent observer checks both ports before release.
					d.wait(t, "urgent.denied", time.Second)
				}
				if missed && (i == 3 || i == 4) {
					stage := []string{"urgent.withdraw", "urgent.receipt"}[i-3]
					d.signal(t, stage)
					d.wait(t, stage+".checked", time.Second)
				}
				if scheduled && (i == 5 || i == 6) {
					stage := []string{"outage.withdraw", "outage.receipt"}[i-5]
					d.signal(t, stage)
					d.wait(t, stage+".checked", time.Second)
				}
				for k, v := range rec.Header() {
					w.Header()[k] = v
				}
				w.WriteHeader(rec.Code)
				_, _ = w.Write(rec.Body.Bytes())
				return
			}
		}
		var nonce, gen, installation, reservation uuid.UUID
		switch r.URL.Path {
		case portWithdrawalPath:
			var q portWithdrawalQuery
			if !remote || json.Unmarshal(data, &q) != nil || q.Withdrawal != 4 {
				t.Error("withdraw identity")
			}
			nonce, gen, installation, reservation = q.Nonce, q.Generation, q.Installation, q.Reservation
		case portCleanupPath:
			var q portCleanupQuery
			err := json.Unmarshal(data, &q)
			want := int64(3)
			if activate && !lost && (router || q.Reservation == issued[0].Request.ID) {
				want = 4
			}
			if err != nil || q.Withdrawal != want {
				t.Error("bad withdrawal")
			}
			nonce, gen, installation, reservation = q.Nonce, q.Generation, q.Installation, q.Reservation
		case portPermitPath:
			var q portPermitQuery
			if json.Unmarshal(data, &q) != nil {
				t.Error("bad check")
			}
			nonce, gen, installation, reservation = q.Nonce, q.Generation, q.Installation, q.Reservation
		default:
			t.Error("unknown route")
			w.WriteHeader(400)
			return
		}
		if err != nil || r.Method != "POST" {
			t.Error("unknown request")
			w.WriteHeader(400)
			return
		}
		r.Body = io.NopCloser(bytes.NewReader(data))
		rec := httptest.NewRecorder()
		routes.ServeHTTP(rec, r)
		mu.Lock()
		x := issued[len(codes)%2]
		stage := ""
		if remote && r.URL.Path == portCleanupPath {
			if len(codes) == 4 {
				stage = "receipt-tcp"
			} else if len(codes) == 5 {
				stage = "receipt-udp"
			}
		} else if router && r.URL.Path == portCleanupPath {
			switch len(codes) {
			case 4:
				stage = "receipt-tcp"
			case 5:
				stage = "receipt-pending"
			case 6:
				stage = "receipt-udp"
				x = issued[1]
			}
		}
		if r.URL.Path == portWithdrawalPath {
			i := len(withdrawals)
			x = issued[i%2]
			if i >= 4 && i < 8 {
				stage = []string{"close-tcp", "close-udp", "drain-tcp", "drain-udp"}[i-4]
			}
			withdrawals = append(withdrawals, rec.Code)
		} else if r.URL.Path == portPermitPath {
			i := len(permits)
			// After the six alternating probes, TCP activation reads twice.
			// Only a committed activation can trigger two owner permit reads.
			if router && i >= 6 {
				// TCP pair, UDP pair, then two complete owner readbacks.
				if i < 10 {
					i = (i - 6) / 2
				}
			} else if activate && i >= 6 {
				tcpReads := 2
				if !lost {
					tcpReads += 2
				}
				i = max(0, i-6-tcpReads+1)
			}
			x = issued[i%2]
			permits = append(permits, rec.Code)
		} else {
			codes = append(codes, rec.Code)
		}
		if seen[nonce] || nonce == uuid.Nil || gen != x.Generation || installation != x.Installation || reservation != x.Request.ID {
			t.Error("unexpected receipt request")
		}
		seen[nonce] = true
		denied := lost && r.URL.Path == portPermitPath && len(permits) == 8 && rec.Code == 409
		inject := r.URL.Path == portPermitPath && rec.Code == 200 && (lost && len(permits) == 7 || exportLoss && len(permits) == 9)
		mu.Unlock()
		if scheduled && (stage == "close-tcp" || stage == "close-udp") {
			if _, err := lookup(r.Context(), awgports.ReservationRef{ID: reservation, Version: 2}); err == nil {
				t.Error("withdrawing reservation still available")
			}
		}
		if stage != "" {
			d.signal(t, stage)
			d.wait(t, stage+".checked", time.Second)
		}
		if denied {
			d.signal(t, "permit.denied")
			d.wait(t, "permit.pending", 2*time.Second)
		}
		if inject {
			// Delay the first positive readback until the lab has removed
			// the element. Do not synthesize either HTTP status.
			d.signal(t, "permit.ready")
			d.wait(t, "permit.lost", 3*time.Second)
		}
		for k, v := range rec.Header() {
			w.Header()[k] = v
		}
		w.WriteHeader(rec.Code)
		_, _ = w.Write(rec.Body.Bytes())
	})
	hs := &http.Server{Handler: h, ReadTimeout: 4 * time.Second, WriteTimeout: 5 * time.Second}
	done := make(chan error, 1)
	go func() { done <- hs.Serve(tls.NewListener(ln, config)) }()
	defer hs.Close()
	d.signal(t, "listening")
	d.wait(t, "released", 40*time.Second)
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	if hs.Shutdown(ctx) != nil || <-done != http.ErrServerClosed {
		t.Fatal("server shutdown")
	}
	mu.Lock()
	defer mu.Unlock()
	expectedInstalls := []int{200, 409, 200, 409, 200, 409, 200, 409, 200, 200, 200, 200}
	expectedRecovery := []int{409, 200, 200, 200, 200}
	if scheduled {
		expectedRecovery = append(expectedRecovery, 200, 200)
		expectedInstalls = []int{200, 200, 200, 200, 200, 200, 200, 200, 409, 200}
		for _, x := range issued {
			if _, err := lookup(ctx, awgports.ReservationRef{ID: x.Request.ID, Version: 2}); err == nil {
				t.Fatal("released reservation still available")
			}
		}
	}
	wantStaged, wantCommits := 3, 3
	if after == 5 || after == 6 {
		wantStaged++
		wantCommits++
		expectedInstalls[len(expectedInstalls)-2] = 200
	}
	if after == 4 {
		outageRequest := outage.prepared.Load()
		if outageRequest == nil {
			t.Fatal("absent closed ARM")
		}
		wantStaged++
		expectedInstalls[len(expectedInstalls)-2] = 200
		for id, q := range staged {
			if (q.Installation == outageRequest.Installation) == committed[id] {
				t.Fatal("commit of unconfirmed transaction or lost accepted command")
			}
		}
	}
	wantConfirmed := 3
	if after == 6 {
		wantConfirmed++
	}
	if install {
		wantOpen := 3
		if interruptOpen {
			wantOpen++
		}
		if len(opened) != wantOpen || len(confirmed) != wantConfirmed || len(staged) != wantStaged || len(committed) != wantCommits {
			t.Errorf("install counts arm=%d commit=%d confirmed=%d open=%d", len(staged), len(committed), len(confirmed), len(opened))
		}
		if !slices.Equal(recovery, expectedRecovery) {
			t.Errorf("recovery statuses %v", recovery)
		}
		if !slices.Equal(installs, expectedInstalls) {
			t.Errorf("install statuses %v", installs)
		}
	}
	want := []int{409, 409, 409, 409, 200, 200}
	if router {
		want = append(want, 200, 200, 200, 200, 200, 200, 200, 200)
	} else if activate {
		last := 200
		if lost {
			last = 409
		}
		want = append(want, 200, last)
		if !lost {
			ownerFinal := 200
			if exportLoss {
				ownerFinal = 409
			}
			want = append(want, 200, ownerFinal)
		}
		want = append(want, 200)
	}
	if remote {
		want = append(want, 200, 200, 409, 409)
		if !slices.Equal(withdrawals, []int{409, 409, 409, 409, 409, 409, 200, 200}) {
			t.Fatal("withdrawal sequence")
		}
	} else {
		want = append(want, 409, 200, 409, 409)
	}
	if !slices.Equal(permits, want) {
		t.Fatal("permit check sequence")
	}
	expected := []int{409, 409, 409, 409, 200, 200}
	if remote {
		expected = []int{409, 409, 409, 409, 200, 200}
	} else if router {
		expected = []int{409, 409, 409, 409, 200, 409, 200}
	}
	if !slices.Equal(codes, expected) {
		t.Fatal("missing or repeated cleanup request")
	}
	d.signal(t, "observed")
}
