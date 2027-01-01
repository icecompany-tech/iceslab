//go:build linux && iceslab_rotation_lab

package parity_test

import (
	"bytes"
	"context"
	"encoding/json"
	"github.com/google/uuid"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

type rotationNode string

func (dir rotationNode) Start(t *testing.T, setup rotationSetup, received chan<- entryJobCommand) (string, func()) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
	t.Cleanup(cancel)
	node := exec.CommandContext(ctx, filepath.Join(string(dir), "node.test"), "-test.v", "-test.run", "^TestE4AccountRotationAgent$", "-test.timeout=85s")
	node.Env = []string{"PATH=/nonexistent", "ICESLAB_ROTATION_LAB=" + string(dir), "ICESLAB_ROTATION_PARENT=" + os.Getenv("ICESLAB_ROTATION_PARENT")}
	node.Env = append(node.Env, "ICESLAB_ROTATION_PARTIAL="+os.Getenv("ICESLAB_ROTATION_PARTIAL"))
	in, err := node.StdinPipe()
	if err != nil {
		t.Fatal("node setup pipe")
	}
	read, send, err := os.Pipe()
	if err != nil {
		t.Fatal("node receipt pipe")
	}
	node.ExtraFiles = []*os.File{send}
	var log bytes.Buffer
	node.Stdout, node.Stderr = &log, &log
	if node.Start() != nil {
		t.Fatal("start test node")
	}
	send.Close()
	stopped := false
	stop := func() {
		if stopped {
			return
		}
		stopped = true
		in.Close()
		err := node.Wait()
		output := log.String()
		if err != nil || strings.Count(output, "=== RUN   ") != 1 || !strings.Contains(output, "=== RUN   TestE4AccountRotationAgent\n") ||
			strings.Count(output, "--- PASS: TestE4AccountRotationAgent (") != 1 || !strings.HasSuffix(output, "\nPASS\n") ||
			strings.Contains(output, "--- SKIP:") || strings.Contains(output, "--- FAIL:") || strings.Contains(output, "WARNING: DATA RACE") {
			for _, loc := range regexp.MustCompile(`(?m)^\s*([a-z0-9_]+_test\.go:[0-9]+):`).FindAllStringSubmatch(output, -1) {
				t.Logf("node location %s", loc[1])
			}
			t.Error("rotation node did not complete cleanly")
		}
		read.Close()
		cancel()
	}
	t.Cleanup(stop)
	if json.NewEncoder(in).Encode(setup) != nil {
		t.Fatal("send node setup")
	}
	dec := json.NewDecoder(read)
	var addr string
	if dec.Decode(&addr) != nil || !regexp.MustCompile(`^127\.0\.0\.1:[0-9]+$`).MatchString(addr) {
		t.Fatal("rotation node startup")
	}
	go func() {
		for {
			var cmd entryJobCommand
			if dec.Decode(&cmd) != nil {
				return
			}
			select {
			case received <- cmd:
			case <-ctx.Done():
				return
			}
		}
	}()
	return addr, stop
}

func (dir rotationNode) Probe(t *testing.T, records []rotationSample) {
	t.Helper()
	stage := strconv.Itoa(len(records))
	name := filepath.Join(string(dir), "records"+stage)
	raw, err := json.Marshal(records)
	if err != nil || os.WriteFile(name+".tmp", raw, 0600) != nil || os.Rename(name+".tmp", name) != nil {
		t.Fatal("publish private samples")
	}
	dir.waitStage(t, stage)
}

func (dir rotationNode) Link(t *testing.T, stage string) {
	t.Helper()
	if os.WriteFile(filepath.Join(string(dir), "records"+stage), nil, 0600) != nil {
		t.Fatal("signal link check")
	}
	dir.waitStage(t, stage)
}

func (dir rotationNode) waitStage(t *testing.T, stage string) {
	t.Helper()
	name := filepath.Join(string(dir), "records"+stage)
	deadline := time.Now().Add(24 * time.Second)
	for _, iface := range []string{"awg0", "awg3"} {
		for {
			if _, err := os.Stat(name + "." + iface); err == nil {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("missing stage %s %s", stage, iface)
			}
			time.Sleep(30 * time.Millisecond)
		}
	}
}

// Wait for River's durable pending outcome before probing either tunnel.
// The observer neither reschedules the job nor edits the desired state.
func (dir rotationNode) pending(t *testing.T, f productAccessOperator, node uuid.UUID, failed entryJobCommand, received <-chan entryJobCommand) (entryJobCommand, int64) {
	t.Helper()
	var job int64
	var due time.Time
	deadline := time.Now().Add(5 * time.Second)
	for {
		var count, pending int
		err := f.pool.QueryRow(f.ctx, `SELECT count(*),
 count(*) FILTER (WHERE state='scheduled' AND metadata#>>'{output,state}'='agent-unconfirmed'
 AND metadata#>>'{output,revision}'=$3 AND metadata#>>'{output,action}' IS NULL),
 coalesce(max(id),0),coalesce(max(scheduled_at),now())
 FROM panel.river_job WHERE kind='membership_node' AND args->>'userId'=$1 AND args->>'nodeId'=$2
 AND (state!='completed' OR (metadata#>>'{output,revision}')::bigint >= $3::text::bigint)`,
			failed.UserID.String(), node.String(), strconv.FormatInt(failed.Revision, 10)).Scan(&count, &pending, &job, &due)
		if err != nil || count != 1 || time.Now().After(deadline) {
			t.Fatal("pending job absent, duplicated or already confirmed")
		}
		if pending == 1 {
			break
		}
		time.Sleep(30 * time.Millisecond)
	}
	if delay := time.Until(due); delay < 10*time.Second || delay > 16*time.Second {
		t.Fatal("unexpected pending retry delay")
	}
	cmd := failed.Add.Credentials
	sample := rotationSample{Public: cmd.AmneziaWGPublicKey, Addresses: [2]string{cmd.AmneziaWGAllowedIP, cmd.AmneziaWGAllowedIP3}}
	data, err := json.Marshal(sample)
	name := filepath.Join(string(dir), "recordspending")
	if err != nil || os.WriteFile(name+".tmp", data, 0600) != nil || os.Rename(name+".tmp", name) != nil {
		t.Fatal("publish pending target")
	}
	dir.waitStage(t, "pending")
	if time.Until(due) < time.Second {
		t.Fatal("partial probes crossed retry boundary")
	}
	select {
	case next := <-received:
		if time.Now().Before(due) || next.UserID != failed.UserID || next.Revision <= failed.Revision || !reflect.DeepEqual(next.Add, failed.Add) {
			t.Fatal("invalid recovery attempt")
		}
		return next, job
	case <-time.After(24 * time.Second):
		t.Fatal("River did not retry partial delivery")
	}
	return entryJobCommand{}, 0
}

// Only fresh synthetic data from this test may enter the private TUN lab.
// No persistent credentials, network destinations or output path in the API.
func TestE4RotationTunnelSource(t *testing.T) {
	dir := os.Getenv("ICESLAB_ROTATION_LAB")
	state, err := os.Lstat(dir)
	ns, nsErr := os.Readlink("/proc/self/ns/net")
	parent := os.Getenv("ICESLAB_ROTATION_PARENT")
	links, linkErr := net.Interfaces()
	if os.Geteuid() == 0 || !regexp.MustCompile(`^/tmp/iceslab-rotation\.[a-zA-Z0-9]{8}$`).MatchString(dir) ||
		err != nil || !state.IsDir() || state.Sys().(*syscall.Stat_t).Uid != uint32(os.Geteuid()) || state.Mode().Perm() != 0700 || nsErr != nil || parent == "" || ns == parent ||
		linkErr != nil || len(links) != 1 || links[0].Name != "lo" {
		t.Fatal("requires private rotation lab")
	}
	var data rotationSamples
	if os.Getenv("ICESLAB_ROTATION_AGENT") == "1" {
		data.Bridge = rotationNode(dir)
		if os.Getenv("ICESLAB_ROTATION_PARTIAL") == "1" {
			data.Pending = rotationNode(dir).pending
		}
	}
	checkCredentialRotation(t, &data)
	expected := 4
	if data.Bridge != nil {
		expected = 6
	}
	if t.Failed() || len(data.Records) != expected {
		t.Fatal("incomplete rotation source")
	}
	if data.Bridge != nil {
		return
	}
	out, err := os.OpenFile(filepath.Join(dir, "samples.json"), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		t.Fatal("create private samples")
	}
	writeErr := json.NewEncoder(out).Encode(data)
	if err = out.Close(); writeErr != nil || err != nil {
		t.Fatal("write private samples")
	}
}
