//go:build linux

package server

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net"
	"net/http"
	"os"
	"os/exec"
	"reflect"
	"strings"
	"syscall"
	"testing"
	"time"

	ng "github.com/icecompany-tech/iceslab/apps/node/internal/nativegre"
)

// The mTLS server stays alive. Only its route executor, private directory
// lease and in-process nft receipts belong to the crash victim. A socketpair
// carries the four decoded commands, in order, without a listening socket.
type abWorkerInput struct {
	Dir, Binary string
	ID          ng.JournalIdentity
	View        ng.Observation
	Expected    ng.Admission
	Plan        ng.FencePlan
	Link        int
	// The veth is permanent. Carry the synthetic route projection across
	// process loss, independently of the on-disk executor state.
	Route         *ng.NetlinkPlan
	ExpiredReplay *ng.NativeGREPrepareRequest
}

type abWorker struct {
	cmd  *exec.Cmd
	conn net.Conn
	in   *json.Decoder
	out  *json.Encoder
}

func startABWorker(t *testing.T, input abWorkerInput) *abWorker {
	t.Helper()
	pair, err := syscall.Socketpair(syscall.AF_UNIX, syscall.SOCK_STREAM|syscall.SOCK_CLOEXEC, 0)
	if err != nil {
		t.Fatal("route worker pair")
	}
	parent, child := os.NewFile(uintptr(pair[0]), "parent"), os.NewFile(uintptr(pair[1]), "child")
	defer parent.Close()
	defer child.Close()
	conn, err := net.FileConn(parent)
	if err != nil {
		t.Fatal("worker stream")
	}
	t.Cleanup(func() { _ = conn.Close() })
	cmd := exec.CommandContext(t.Context(), "/proc/self/exe", "-test.run=^TestABRouteWorker$", "-test.count=1", "-test.timeout=45s")
	cmd.ExtraFiles = []*os.File{child}
	cmd.SysProcAttr = &syscall.SysProcAttr{Pdeathsig: syscall.SIGKILL}
	cmd.Env = []string{"ICESLAB_AB_ROUTE_WORKER=1"}
	for _, name := range []string{"parent_net", "parent_user", "parent_mnt", "ICESLAB_AWG_FENCE_NFT_SHA256", "ICESLAB_AWG_FENCE_LAB", "ICESLAB_E4_AWG_AB", "ICESLAB_E4_AWG_AB_CRASH"} {
		cmd.Env = append(cmd.Env, name+"="+os.Getenv(name))
	}
	if cmd.Start() != nil {
		t.Fatal("start isolated route worker")
	}
	t.Cleanup(func() {
		if cmd.ProcessState == nil {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
			t.Error("unfinished route worker")
		}
	})
	w := &abWorker{cmd, conn, json.NewDecoder(conn), json.NewEncoder(conn)}
	var pid int
	if conn.SetDeadline(time.Now().Add(5*time.Second)) != nil || w.out.Encode(input) != nil || w.in.Decode(&pid) != nil || pid != cmd.Process.Pid {
		t.Fatal("route worker did not recover")
	}
	return w
}

// The parent still authenticates, bounds and strictly decodes every command
// via nativeGREPost. Only the child has the journal lock during revision 2.
func abCommand[I, O any](s *Server, worker *abWorker) http.HandlerFunc {
	return nativeGREPost(s, func(_ *ng.Control, ctx context.Context, cmd I) (O, error) {
		var reply O
		deadline := time.Now().Add(4 * time.Second)
		if d, ok := ctx.Deadline(); ok && d.Before(deadline) {
			deadline = d
		}
		if worker.conn.SetDeadline(deadline) != nil || worker.out.Encode(cmd) != nil || worker.in.Decode(&reply) != nil {
			return reply, ng.ErrJournalUnavailable
		}
		return reply, nil
	})
}

func (w *abWorker) routes(cfg Config) *http.ServeMux {
	m := http.NewServeMux()
	s := &Server{cfg: cfg}
	m.HandleFunc(ng.NativeGREPreparePath, abCommand[ng.NativeGREPrepareRequest, ng.NativeGREFence](s, w))
	m.HandleFunc(ng.NativeGREProbePath, abCommand[ng.NativeGREFence, ng.NativeGREACK](s, w))
	m.HandleFunc(ng.NativeGRECommitPath, abCommand[ng.NativeGRECommitRequest, ng.NativeGREFence](s, w))
	m.HandleFunc(ng.NativeGRERevokePath, abCommand[ng.NativeGREFence, ng.NativeGREFence](s, w))
	return m
}

// Replay goes to the same replacement process that performed recovery.
// A lost pipe or an unready gate must not become a conflict response.
func (w *abWorker) replayRoute(cfg Config) *http.ServeMux {
	m := http.NewServeMux()
	m.HandleFunc(ng.NativeGREPreparePath, nativeGREPost(&Server{cfg: cfg}, func(_ *ng.Control, ctx context.Context, cmd ng.NativeGREPrepareRequest) (ng.NativeGREFence, error) {
		var reply string
		if ctx.Err() != nil || w.conn.SetDeadline(time.Now().Add(3*time.Second)) != nil || w.out.Encode(cmd) != nil ||
			w.in.Decode(&reply) != nil || reply != "conflict-closed" {
			return ng.NativeGREFence{}, ng.ErrJournalUnavailable
		}
		return ng.NativeGREFence{}, ng.ErrNativeGREConflict
	}))
	return m
}

func (w *abWorker) crash(t *testing.T, p ng.FencePlan, expired bool) (*ng.NetlinkPlan, *ng.NativeGREPrepareRequest) {
	t.Helper()
	var active ng.NetlinkPlan
	var original ng.NativeGREPrepareRequest
	if w.conn.SetDeadline(time.Now().Add(3*time.Second)) != nil || w.out.Encode("check-live") != nil ||
		w.in.Decode(&active) != nil || w.in.Decode(&original) != nil || active.Owner != p.Owner || active.Tunnel != p.Tunnel ||
		!time.Now().Before(p.ValidUntil.Truncate(time.Second)) || w.cmd.Process.Kill() != nil {
		t.Fatal("missing active route before SIGKILL")
	}
	if w.cmd.Wait() == nil || w.cmd.ProcessState == nil || w.cmd.ProcessState.Sys().(syscall.WaitStatus).Signal() != syscall.SIGKILL {
		t.Fatal("route worker did not die by SIGKILL")
	}
	if expired {
		return &active, &original
	}
	return &active, nil
}

func TestABRouteWorker(t *testing.T) {
	if os.Getenv("ICESLAB_AB_ROUTE_WORKER") != "1" {
		t.Skip("private route crash test child")
	}
	if os.Geteuid() != 0 || os.Getenv("ICESLAB_AWG_FENCE_LAB") != "1" || os.Getenv("ICESLAB_E4_AWG_AB") != "1" || os.Getenv("ICESLAB_E4_AWG_AB_CRASH") != "1" {
		t.Fatal("isolated crash lab required")
	}
	mapping, err := os.ReadFile("/proc/self/uid_map")
	fields := strings.Fields(string(mapping))
	if err != nil || len(fields) != 3 || fields[0] != "0" || fields[1] == "0" || fields[2] != "1" {
		t.Fatal("unmapped worker")
	}
	for _, ns := range []string{"net", "user", "mnt"} {
		got, err := os.Readlink("/proc/self/ns/" + ns)
		if parent := os.Getenv("parent_" + ns); err != nil || !strings.HasPrefix(parent, ns+":[") || !strings.HasSuffix(parent, "]") || parent == got {
			t.Fatal("unsafe worker namespace")
		}
	}
	peer, err := syscall.GetsockoptUcred(3, syscall.SOL_SOCKET, syscall.SO_PEERCRED)
	if err != nil || int(peer.Pid) != os.Getppid() || peer.Uid != 0 {
		t.Fatal("unexpected worker parent")
	}
	f := os.NewFile(3, "control")
	defer f.Close()
	in, out := json.NewDecoder(f), json.NewEncoder(f)
	var x abWorkerInput
	var stat syscall.Stat_t
	if in.Decode(&x) != nil || syscall.Stat("/proc/self/ns/net", &stat) != nil || stat.Ino != x.ID.Namespace || x.View.Namespace != stat.Ino ||
		x.Expected.Plan.Revision != "2" || x.Plan.Owner.Revision != 2 {
		t.Fatal("worker scope")
	}
	want := map[string]bool{"lo": true, x.Plan.Tunnel.Name: true}
	if x.Plan.Side == ng.EntrySide {
		for _, name := range []string{"awg0", "out0", "out1", "obs0"} {
			want[name] = true
		}
	} else if x.Plan.Side == ng.ExitSide {
		want["uplink"], want["plain0"] = true, true
	} else {
		t.Fatal("invalid route side")
	}
	links, err := net.Interfaces()
	if err != nil || len(links) != len(want) {
		t.Fatal("worker topology")
	}
	for _, i := range links {
		if !want[i.Name] || i.Flags&net.FlagUp == 0 {
			t.Fatal("unexpected worker link")
		}
	}
	for _, family := range []string{"-4", "-6"} {
		raw, err := exec.CommandContext(t.Context(), "/usr/sbin/ip", "-j", family, "route", "show", "table", "all", "default").Output()
		var routes []json.RawMessage
		if err != nil || json.Unmarshal(raw, &routes) != nil || routes == nil || len(routes) > 0 {
			t.Fatal("worker default route")
		}
	}
	data, err := os.ReadFile(x.Binary)
	digest := sha256.Sum256(data)
	if err != nil || hex.EncodeToString(digest[:]) != os.Getenv("ICESLAB_AWG_FENCE_NFT_SHA256") {
		t.Fatal("worker nft identity")
	}
	driver, err := ng.NewLinuxNFTCommand(x.Binary, stat.Ino)
	if err != nil {
		t.Fatal("worker driver")
	}
	endpoint := ng.Endpoint{Namespace: stat.Ino, NodeID: x.ID.NodeID, Generation: x.Plan.Owner.Generation}
	gate, err := ng.NewLinuxNFTFence(endpoint, x.ID, driver, func(ctx context.Context, o ng.Owner, tunnel ng.Tunnel) (int, error) {
		i, e := driver.InterfaceIndex(ctx, tunnel.Name)
		if e != nil || i != x.Link || o != x.Plan.Owner || tunnel != x.Plan.Tunnel {
			return 0, ng.ErrNativeGREConflict
		}
		return i, nil
	})
	if err != nil {
		t.Fatal("worker gate")
	}
	lab := &abEntryLab{dir: x.Dir, id: x.ID, view: x.View, expected: x.Expected, route: x.Route}
	ctx := t.Context()
	if x.Route != nil {
		lab.assertState(t, x.Plan, ng.Active)
	}
	r, err := ng.OpenRecoveredExecutor(ctx, endpoint, lab, gate, x.Dir, x.ID)
	if err != nil {
		t.Fatal("worker executor")
	}
	if x.Route != nil {
		lab.assertState(t, x.Plan, ng.Closed)
		expired := x.ExpiredReplay != nil
		if gate.CheckOpen(ctx, x.Plan) != ng.ErrNativeGREUnready || !abRecoveryWindow(x.Plan.ValidUntil, expired) ||
			out.Encode(os.Getpid()) != nil {
			t.Fatal("live permit after restart")
		}
		c, err := ng.NewControl(r.Executor, lab.inspect, lab)
		if err != nil {
			t.Fatal("replacement control")
		}
		var replay ng.NativeGREPrepareRequest
		want, result := ng.ErrNativeGREConflict, "conflict-closed"
		if expired {
			var signal string
			if in.Decode(&signal) != nil || signal != "replay-expired" {
				t.Fatal("missing expired replay barrier")
			}
			replay = *x.ExpiredReplay
			want, result = ng.ErrNativeGREUnready, "expired-closed"
		} else if in.Decode(&replay) != nil {
			t.Fatal("receive live replay")
		}
		if !reflect.DeepEqual(replay.Plan, x.Expected.Plan) || !replay.Fence.ValidUntil.Equal(x.Plan.ValidUntil) || replay.Fence.AttemptID != x.Plan.Owner.AttemptID || replay.Fence.NodeID != x.ID.NodeID {
			t.Fatal("invalid recovered request")
		}
		if reply, err := c.Prepare(ctx, replay); err != want || reply != (ng.NativeGREFence{}) || gate.CheckOpen(ctx, x.Plan) != ng.ErrNativeGREUnready {
			t.Fatal("stale prepare reopened recovered path")
		}
		lab.assertState(t, x.Plan, ng.Closed)
		if out.Encode(result) != nil {
			t.Fatal("replay result")
		}
		var stop string
		if in.Decode(&stop) != nil || stop != "stop" || gate.CheckOpen(ctx, x.Plan) != ng.ErrNativeGREUnready || !abRecoveryWindow(x.Plan.ValidUntil, expired) || r.Close(ctx) != nil {
			t.Fatal("worker shutdown")
		}
		return
	}
	c, err := ng.NewControl(r.Executor, lab.inspect, lab)
	if err != nil || out.Encode(os.Getpid()) != nil {
		t.Fatal("worker control")
	}
	var prep ng.NativeGREPrepareRequest
	var probe, stale ng.NativeGREFence
	var commit ng.NativeGRECommitRequest
	if in.Decode(&prep) != nil || !reflect.DeepEqual(prep.Plan, x.Expected.Plan) {
		t.Fatal("worker prepare")
	}
	a, err := c.Prepare(ctx, prep)
	if err != nil || out.Encode(a) != nil || in.Decode(&probe) != nil || probe != prep.Fence {
		t.Fatal("worker probe")
	}
	proof, err := c.Probe(ctx, probe)
	if err != nil || out.Encode(proof) != nil || in.Decode(&commit) != nil || commit.Fence != prep.Fence {
		t.Fatal("worker commit")
	}
	a, err = c.Commit(ctx, commit)
	if err != nil || gate.CheckOpen(ctx, x.Plan) != nil || out.Encode(a) != nil || in.Decode(&stale) != nil || stale.Revision != "1" {
		t.Fatal("worker admission")
	}
	a, err = c.Revoke(ctx, stale)
	if err != nil || gate.CheckOpen(ctx, x.Plan) != nil || out.Encode(a) != nil {
		t.Fatal("late revoke")
	}
	var check string
	if in.Decode(&check) != nil || check != "check-live" || gate.CheckOpen(ctx, x.Plan) != nil {
		t.Fatal("expected live grant")
	}
	lab.assertState(t, x.Plan, ng.Active)
	if out.Encode(lab.route) != nil || out.Encode(prep) != nil || in.Decode(&check) == nil {
		t.Fatal("expected process death")
	}
	t.Fatal("unexpected supervisor disconnect")
}
