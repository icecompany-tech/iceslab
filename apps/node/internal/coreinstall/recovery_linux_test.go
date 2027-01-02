//go:build linux

package coreinstall

import (
	"bytes"
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestCoreInstallJournalRecovery(t *testing.T) {
	if os.Getenv("ICESLAB_T25_JOURNAL") != "1" {
		t.Skip("set ICESLAB_T25_JOURNAL=1 in an isolated user and network namespace")
	}
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	requireCoreInstallJournalNamespace(t)

	const node = "00000000-0000-4000-8000-000000000001"
	const foreign = "00000000-0000-4000-8000-000000000002"
	const absent = "00000000-0000-4000-8000-000000000003"
	digest := strings.Repeat("a", 64)
	identity := Identity{NodeID: node, Fingerprint: strings.Repeat("b", 64)}
	newService := func(dir string) *service {
		return &service{id: identity, dir: dir, ctx: t.Context(), jobs: make(map[string]record)}
	}
	path := func(dir, id string) string { return filepath.Join(dir, id+".json") }
	read := func(name string) []byte {
		t.Helper()
		raw, err := os.ReadFile(name)
		if err != nil {
			t.Fatalf("read journal fixture: %v", err)
		}
		return raw
	}
	at := time.Now().UTC().Add(-time.Minute).Truncate(time.Second)
	rows := []record{
		{Result: Result{ID: "00000000-0000-4000-8000-000000000010", Engine: "xray", Status: "running"}, Digest: digest, At: at},
		{Result: Result{ID: "00000000-0000-4000-8000-000000000011", Engine: "xray", Status: "queued"}, Digest: digest, At: at},
		{Result: Result{ID: "00000000-0000-4000-8000-000000000012", Engine: "xray", Status: "succeeded", Version: "26.3.27"}, Digest: digest, At: at},
		{Result: Result{ID: "00000000-0000-4000-8000-000000000013", Engine: "xray", Status: "failed", Code: "VERSION_NOT_CONFIRMED"}, Digest: digest, At: at},
		{Result: Result{ID: "00000000-0000-4000-8000-000000000014", Engine: "xray", Status: "interrupted", Code: "INSTALL_INTERRUPTED"}, Digest: digest, At: at},
		{Result: Result{ID: "00000000-0000-4000-8000-000000000015", Engine: "amneziawg", Status: "succeeded", Version: "1.0.20260611", ToolsVersion: "v1.0.20260618-2"}, Digest: digest, At: at},
		{Result: Result{ID: "00000000-0000-4000-8000-000000000016", Engine: "naive", Status: "succeeded", Version: "2.11.1"}, Digest: digest, At: at},
		{Result: Result{ID: "00000000-0000-4000-8000-000000000017", Engine: "tproxy-server", Status: "succeeded", Version: strings.Repeat("c", 40)}, Digest: digest, At: at},
		{Result: Result{ID: "00000000-0000-4000-8000-000000000018", Engine: "hysteria", Status: "succeeded", Version: "2.12.3--lab"}, Digest: digest, At: at},
	}
	success := rows[2]
	dir := t.TempDir()
	writer := newService(dir)
	beforeBytes := make(map[string][]byte, len(rows))
	for _, rec := range rows {
		if err := writer.save(rec); err != nil {
			t.Fatalf("save %s fixture: %v", rec.Status, err)
		}
		beforeBytes[rec.ID] = read(path(dir, rec.ID))
	}
	successBytes := beforeBytes[success.ID]

	recovered := newService(dir)
	if err := recovered.recover(); err != nil {
		t.Fatalf("recover valid journal: %v", err)
	}
	get := func(s *service, requestNode, id string, status int) *httptest.ResponseRecorder {
		t.Helper()
		request := httptest.NewRequest(http.MethodGet, "/core-installations/"+id, nil)
		request.Header.Set("X-Iceslab-Node", requestNode)
		response := httptest.NewRecorder()
		s.ServeHTTP(response, request)
		if response.Code != status {
			t.Errorf("GET journal status = %d, want %d", response.Code, status)
		}
		if bytes.Contains(response.Body.Bytes(), []byte(`"digest"`)) || bytes.Contains(response.Body.Bytes(), []byte(digest)) {
			t.Error("GET journal exposed its internal digest")
		}
		return response
	}
	wantBytes := make(map[string][]byte, len(rows))
	for _, before := range rows {
		name := path(dir, before.ID)
		raw := read(name)
		var got record
		if err := strict(raw, &got); err != nil {
			t.Fatalf("decode recovered record: %v", err)
		}
		want := before.Result
		if want.Status == "running" || want.Status == "queued" {
			want.Status = "interrupted"
			want.Code = "INSTALL_INTERRUPTED"
			if !got.At.After(before.At) {
				t.Errorf("%s record did not receive a fresh timestamp", before.Status)
			}
		} else if !bytes.Equal(raw, beforeBytes[before.ID]) {
			t.Errorf("recovery rewrote a neighboring %s record", before.Status)
		}
		if got.Result != want || got.Digest != before.Digest || recovered.jobs[before.ID] != got {
			t.Errorf("%s record was not recovered with the expected durable state", before.Status)
		}
		response := get(recovered, node, before.ID, http.StatusOK)
		var result Result
		if err := strict(response.Body.Bytes(), &result); err != nil || result != want {
			t.Errorf("%s GET did not return the public recovered result", before.Status)
		}
		wantBytes[before.ID] = raw
	}
	get(recovered, foreign, success.ID, http.StatusNotFound)
	get(recovered, node, absent, http.StatusNotFound)

	restarted := newService(dir)
	if err := restarted.recover(); err != nil {
		t.Fatalf("repeat recovery: %v", err)
	}
	for id, raw := range wantBytes {
		if !bytes.Equal(read(path(dir, id)), raw) || restarted.jobs[id] != recovered.jobs[id] {
			t.Error("repeat recovery changed the durable or in-memory result")
		}
	}

	refuse := func(label, id string, raw []byte) {
		t.Helper()
		mixedDir := t.TempDir()
		if err := newService(mixedDir).save(rows[0]); err != nil {
			t.Fatalf("save preceding running fixture: %v", err)
		}
		runningFile := path(mixedDir, rows[0].ID)
		before := read(runningFile)
		s := newService(mixedDir)
		name := path(s.dir, id)
		if err := os.WriteFile(name, raw, 0o600); err != nil {
			t.Fatalf("write %s fixture: %v", label, err)
		}
		if err := s.recover(); err == nil {
			t.Errorf("recover accepted %s", label)
		}
		if len(s.jobs) != 0 || !bytes.Equal(read(runningFile), before) {
			t.Errorf("recover published or changed the journal before rejecting %s", label)
		}
		if persisted, err := os.ReadFile(name); err != nil || !bytes.Equal(persisted, raw) {
			t.Errorf("recover changed or removed the %s fixture", label)
		}
	}

	var fields map[string]any
	if err := json.Unmarshal(successBytes, &fields); err != nil {
		t.Fatalf("decode successful fixture for corruption cases: %v", err)
	}
	for _, tc := range []struct {
		name, field string
		value       any
	}{
		{"missing status", "status", nil},
		{"unknown status", "status", "complete"},
		{"missing timestamp", "at", nil},
		{"zero timestamp", "at", "0001-01-01T00:00:00Z"},
		{"malformed timestamp", "at", "yesterday"},
		{"missing success version", "version", nil},
		{"invalid success version", "version", "not a release version"},
		{"unsafe success version", "version", "release/2.12.3"},
		{"overlong success version", "version", strings.Repeat("a", 65)},
		{"unexpected tools version for Xray", "toolsVersion", "1.0.20260618-2"},
		{"success with interruption code", "code", "INSTALL_INTERRUPTED"},
		{"invalid digest", "digest", strings.Repeat("A", 64)},
		{"unknown engine", "engine", "unrecognized-core"},
	} {
		recordFields := maps.Clone(fields)
		if tc.value == nil {
			delete(recordFields, tc.field)
		} else {
			recordFields[tc.field] = tc.value
		}
		raw, err := json.Marshal(recordFields)
		if err != nil {
			t.Fatalf("encode %s fixture: %v", tc.name, err)
		}
		refuse(tc.name, success.ID, raw)
	}

	refuse("capitalized status key", success.ID, bytes.Replace(successBytes, []byte(`"status"`), []byte(`"Status"`), 1))
	withField := func(raw []byte, field string) []byte {
		return append([]byte("{"+field+","), raw[1:]...)
	}
	for _, tc := range []struct{ label, field string }{
		{"case alias before canonical status", `"Status":"failed"`},
		{"escaped case alias before canonical status", `"\u0053tatus":"failed"`},
		{"Unicode-folded status alias", `"\u017ftatus":"failed"`},
		{"escaped duplicate of the canonical status", `"\u0073tatus":"failed"`},
		{"null code", `"code":null`},
		{"null tools version", `"toolsVersion":null`},
	} {
		refuse(tc.label, success.ID, withField(successBytes, tc.field))
	}
	failed := rows[3]
	refuse("null version on a failed record", failed.ID, withField(beforeBytes[failed.ID], `"version":null`))

	// Both link names and the target stay inside test-owned temporary directories.
	target := path(dir, success.ID)
	for _, link := range []struct {
		name   string
		create func(string, string) error
	}{{"symbolic link", os.Symlink}, {"hard link", os.Link}} {
		s := newService(t.TempDir())
		if err := link.create(target, path(s.dir, success.ID)); err != nil {
			t.Fatalf("create %s journal fixture: %v", link.name, err)
		}
		if err := s.recover(); err == nil {
			t.Errorf("recover accepted a %s as a journal record", link.name)
		}
		if _, ok := s.jobs[success.ID]; ok || !bytes.Equal(read(target), successBytes) {
			t.Errorf("recover exposed a %s or changed its target", link.name)
		}
	}
}

func requireCoreInstallJournalNamespace(t *testing.T) {
	t.Helper()
	for _, ns := range []struct{ kind, parentEnv string }{
		{"user", "ICESLAB_T25_PARENT_USER"},
		{"net", "ICESLAB_T25_PARENT_NET"},
	} {
		prefix := ns.kind + ":["
		parent := os.Getenv(ns.parentEnv)
		if strings.HasPrefix(parent, prefix) && strings.HasSuffix(parent, "]") {
			parent = strings.TrimSuffix(strings.TrimPrefix(parent, prefix), "]")
		}
		outer, err := strconv.ParseUint(parent, 10, 64)
		info, statErr := os.Stat("/proc/thread-self/ns/" + ns.kind)
		if err != nil || outer == 0 || statErr != nil {
			t.Fatalf("cannot establish a distinct %s namespace", ns.kind)
		}
		st, ok := info.Sys().(*syscall.Stat_t)
		if !ok || st.Ino == 0 || st.Ino == outer {
			t.Fatalf("test requires a distinct %s namespace", ns.kind)
		}
	}
	mapping, err := os.ReadFile("/proc/self/uid_map")
	fields := strings.Fields(string(mapping))
	if err != nil || os.Geteuid() != 0 || len(fields) != 3 || fields[0] != "0" || fields[2] != "1" {
		t.Fatal("test requires a single mapped-root UID")
	}
	outer, err := strconv.ParseUint(fields[1], 10, 32)
	if err != nil || outer == 0 {
		t.Fatal("test requires an unprivileged parent UID")
	}
}
