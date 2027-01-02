package server

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"

	"path/filepath"
	"strings"
	"testing"
)

func TestRefusedInboundCanBeCorrectedAndPersisted(t *testing.T) {
	store := filepath.Join(t.TempDir(), "inbounds.json")
	live := &pickyServerCore{fakeCore: fakeCore{name: "xray", engine: "xray", running: true}}
	s := serverWithStore(t, store, live)

	push := func(body string) int {
		req := httptest.NewRequest(http.MethodPost, "/applyInbounds", strings.NewReader(body))
		rec := httptest.NewRecorder()
		s.handleApplyInbounds(rec, req)
		return rec.Code
	}
	if code := push(goodPush); code != http.StatusOK {
		t.Fatalf("baseline push answered %d", code)
	}
	if code := push(refusedPush); code != http.StatusInternalServerError {
		t.Fatalf("refused push answered %d, want 500", code)
	}

	// The core retained i1, refused i2 and accepted i3 in the same push.
	partial, err := readPushStore(store)
	if err != nil {
		t.Fatal("cannot read partially accepted store")
	}
	data, err := json.Marshal(partial.Inbounds)
	if err != nil || len(partial.Inbounds) != 2 || strings.Contains(string(data), "bad-") || !strings.Contains(string(data), "good-1") || !strings.Contains(string(data), "good-3") {
		t.Fatal("unexpected persisted inbound set after partial refusal")
	}

	corrected := `{"inbounds":[
		{"id":"i1","name":"one","protocol":"xray","port":0,"config":{"v":"good-1-corrected"}},
		{"id":"i2","name":"two","protocol":"xray","port":0,"config":{"v":"good-2-corrected"}}
	]}`
	if code := push(corrected); code != http.StatusOK {
		t.Fatalf("corrected push answered %d, want 200", code)
	}

	stored, err := readPushStore(store)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(stored)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "bad-") || len(stored.Inbounds) != 2 {
		t.Fatalf("corrected push left refused state")
	}
	if !strings.Contains(string(raw), "good-1-corrected") || !strings.Contains(string(raw), "good-2-corrected") {
		t.Fatalf("corrected state missing from store")
	}

	fresh := &pickyServerCore{fakeCore: fakeCore{name: "xray", engine: "xray", running: true}}
	restarted := serverWithStore(t, store, fresh)
	restarted.restoreFromStore(context.Background())
	got := strings.Join(fresh.got, " ")
	if strings.Contains(got, "bad-") || !strings.Contains(got, "good-1-corrected") || !strings.Contains(got, "good-2-corrected") {
		t.Fatalf("restart did not retain the corrected inbound set")
	}
	if len(fresh.got) != 2 {
		t.Fatalf("restart applied %d inbound configs, want 2", len(fresh.got))
	}
}
