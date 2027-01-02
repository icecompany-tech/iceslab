//go:build linux

package nativegre

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func projectionJournalPlan(t *testing.T, f fixture) NetlinkPlan {
	t.Helper()
	drawing, err := Compile(f.plan, f.pair, f.exit, f.entry.Claims, f.now)
	if err != nil {
		t.Fatal(err)
	}
	return drawing.Netlink
}

func projectionJournalText(t *testing.T, plan NetlinkPlan) string {
	t.Helper()
	raw, err := json.Marshal(plan)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func writeProjectionJournalSnapshot(t *testing.T, path string, snapshot journalSnapshot) {
	t.Helper()
	body, err := json.Marshal(snapshot)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(body)
	data := make([]byte, 0, sha256.Size+len(body))
	data = append(data, sum[:]...)
	data = append(data, body...)
	if err := os.WriteFile(filepath.Join(path, journalFile), data, 0o600); err != nil {
		t.Fatal(err)
	}
}

func rewriteProjectionJournalBody(t *testing.T, path string, mutate func([]byte) []byte) {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(path, journalFile))
	if err != nil {
		t.Fatal(err)
	}
	if len(raw) <= sha256.Size {
		t.Fatal("journal body is missing")
	}
	body := mutate(append([]byte(nil), raw[sha256.Size:]...))
	sum := sha256.Sum256(body)
	data := make([]byte, 0, sha256.Size+len(body))
	data = append(data, sum[:]...)
	data = append(data, body...)
	if err := os.WriteFile(filepath.Join(path, journalFile), data, 0o600); err != nil {
		t.Fatal(err)
	}
}

func readProjectionJournalRecord(t *testing.T, path string, id JournalIdentity, slot Slot) (Record, error) {
	t.Helper()
	j, err := lockFileJournal(path, id)
	if err != nil {
		return Record{}, err
	}
	defer j.release()
	unlock, err := j.Lock(t.Context(), slot)
	if err != nil {
		return Record{}, err
	}
	r, err := j.Load(t.Context(), slot)
	unlock()
	return r, err
}

func TestProjectionJournalTransition(t *testing.T) {
	f, id, _, _ := journalFixture()
	plan := projectionJournalPlan(t, f)
	projection := projectionJournalText(t, plan)
	preparing := journalRecord(t, f, Preparing)
	preparing.Projection = projection
	prepared := journalRecord(t, f, Prepared)
	prepared.Projection = projection
	closing := journalRecord(t, f, Closing)
	closing.Projection = projection
	closed := journalRecord(t, f, Closed)

	if !journalTransition(preparing, prepared) || !journalTransition(prepared, closing) {
		t.Fatal("exact projection must survive Preparing to Closing")
	}
	changed := prepared
	changed.Projection = projectionJournalText(t, func() NetlinkPlan {
		foreign := plan
		foreign.Owner.AttemptID = testID(91)
		return foreign
	}())
	if journalTransition(prepared, changed) || journalTransition(prepared, journalRecord(t, f, Closing)) {
		t.Fatal("projection substitution or disappearance must be rejected before Closed")
	}
	if !journalTransition(closing, closed) || closed.Projection != "" {
		t.Fatal("Closed must clear the projection")
	}

	legacyPreparing := journalRecord(t, f, Preparing)
	legacyPrepared := journalRecord(t, f, Prepared)
	if !journalTransition(legacyPreparing, legacyPrepared) {
		t.Fatal("legacy empty projection must remain compatible")
	}

	path := initializeTestJournal(t, id)
	j, err := lockFileJournal(path, id)
	if err != nil {
		t.Fatal(err)
	}
	defer j.release()
	for _, record := range []Record{preparing, prepared, closing, closed} {
		if err := storeInventoryJournalRecord(t.Context(), j, record); err != nil {
			t.Fatal(err)
		}
	}
	got := loadTestRecord(t, j, closed.Owner.Slot)
	if got.Projection != "" || got.Phase != Closed {
		t.Fatal("stored Closed record retained a projection")
	}
}

func TestProjectionJournalRouteACKTransition(t *testing.T) {
	f := testFixture()
	preparing := journalRecord(t, f, Preparing)
	prepared := journalRecord(t, f, Prepared)
	closing := journalRecord(t, f, Closing)
	closed := journalRecord(t, f, Closed)
	receipt := "synthetic-route-receipt"
	prepared.RouteACK = receipt
	closing.RouteACK = receipt
	if !journalTransition(preparing, prepared) || !journalTransition(prepared, closing) {
		t.Fatal("route receipt was not installed or retained in the lifecycle")
	}
	changed := closing
	changed.RouteACK = "different-route-receipt"
	if journalTransition(prepared, changed) {
		t.Fatal("route receipt changed after Prepared")
	}
	if !journalTransition(closing, closed) || closed.RouteACK != "" {
		t.Fatal("Closing to Closed did not clear the route receipt")
	}
	wrongPhase := preparing
	wrongPhase.RouteACK = receipt
	if journalTransition(preparing, wrongPhase) {
		t.Fatal("route receipt was installed while remaining in Preparing")
	}
}

func TestProjectionJournalRouteIntentTransition(t *testing.T) {
	f := testFixture()
	preparing := journalRecord(t, f, Preparing)
	preparing.Projection = "projection"
	withIntent := preparing
	withIntent.RouteIntent = "synthetic-route-intent"
	if !journalTransition(preparing, withIntent) {
		t.Fatal("route intent was not admitted by the Preparing CAS")
	}
	prepared := journalRecord(t, f, Prepared)
	prepared.Projection = preparing.Projection
	prepared.RouteIntent = withIntent.RouteIntent
	prepared.RouteACK = withIntent.RouteIntent
	if !journalTransition(withIntent, prepared) {
		t.Fatal("Prepared did not bind the ACK to the route intent")
	}
	opening := prepared
	opening.Phase = Opening
	if !journalTransition(prepared, opening) {
		t.Fatal("route intent was not retained through Opening")
	}
	active := opening
	active.Phase = Active
	if !journalTransition(opening, active) {
		t.Fatal("route intent was not retained through Active")
	}
	closing := active
	closing.Phase = Closing
	closing.ProbeSHA = [32]byte{}
	if !journalTransition(active, closing) {
		t.Fatal("Closing did not retain the route ACK")
	}
	changed := closing
	changed.RouteIntent = "different-route-intent"
	if journalTransition(closing, changed) {
		t.Fatal("route intent changed before Closed")
	}
	cleared := closing
	cleared.RouteACK = ""
	if journalTransition(active, cleared) {
		t.Fatal("Active to Closing cleared an acknowledged route")
	}
	directClosing := withIntent
	directClosing.Phase = Closing
	if !journalTransition(withIntent, directClosing) {
		t.Fatal("Preparing to Closing did not allow cleanup without ACK")
	}
	closed := closing
	closed.Phase = Closed
	closed.Projection = ""
	closed.RouteACK = ""
	closed.RouteIntent = ""
	if !journalTransition(closing, closed) {
		t.Fatal("Closing to Closed rejected intent cleanup")
	}
	initial := preparing
	initial.RouteIntent = withIntent.RouteIntent
	if journalTransition(Record{}, initial) {
		t.Fatal("new owner accepted a route intent before the Preparing CAS")
	}
}

func duplicateProjectionKey(body []byte) []byte {
	key := []byte(`"Projection":`)
	start := bytes.Index(body, key)
	if start < 0 {
		return nil
	}
	value := start + len(key)
	if value >= len(body) || body[value] != '"' {
		return nil
	}
	for i := value + 1; i < len(body); i++ {
		if body[i] == '\\' {
			i++
			continue
		}
		if body[i] == '"' {
			duplicate := []byte(`,"Projection":""`)
			out := make([]byte, 0, len(body)+len(duplicate))
			out = append(out, body[:i+1]...)
			out = append(out, duplicate...)
			out = append(out, body[i+1:]...)
			return out
		}
	}
	return nil
}

func TestProjectionJournalStrictRead(t *testing.T) {
	f, id, _, _ := journalFixture()
	plan := projectionJournalPlan(t, f)
	projection := projectionJournalText(t, plan)
	base := journalRecord(t, f, Prepared)
	base.Projection = projection

	tests := []struct {
		name   string
		record func(Record) Record
		raw    func([]byte) []byte
	}{
		{name: "invalid_json", record: func(r Record) Record { r.Projection = "{"; return r }},
		{name: "owner_mismatch", record: func(r Record) Record {
			r.Owner.NodeID = testID(92)
			r.Projection = ""
			return r
		}},
		{name: "incomplete_plan", record: func(r Record) Record {
			bad := plan
			bad.Tunnel.Name = ""
			r.Projection = projectionJournalText(t, bad)
			return r
		}},
		{name: "foreign_plan", record: func(r Record) Record {
			bad := plan
			bad.Owner.AttemptID = testID(93)
			r.Projection = projectionJournalText(t, bad)
			return r
		}},
		{name: "duplicate_key", raw: duplicateProjectionKey},
		{name: "spaces", raw: func(body []byte) []byte { return append([]byte(" "), body...) }},
		{name: "trailing_data", raw: func(body []byte) []byte { return append(body, []byte("{}")...) }},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			path := initializeTestJournal(t, id)
			record := base
			if test.record != nil {
				record = test.record(record)
			}
			writeProjectionJournalSnapshot(t, path, journalSnapshot{
				Version: 1, Identity: id, Records: []Record{record},
			})
			if test.raw != nil {
				rewriteProjectionJournalBody(t, path, test.raw)
			}
			_, err := readProjectionJournalRecord(t, path, id, base.Owner.Slot)
			if !errors.Is(err, ErrJournalUnavailable) {
				t.Fatalf("invalid projection was accepted: error=%v", err)
			}
		})
	}
}

func TestProjectionJournalLegacyEmptyCompatibility(t *testing.T) {
	f, id, _, _ := journalFixture()
	path := initializeTestJournal(t, id)
	j, err := lockFileJournal(path, id)
	if err != nil {
		t.Fatal(err)
	}
	defer j.release()
	for _, phase := range []Phase{Preparing, Prepared, Closing, Closed} {
		record := journalRecord(t, f, phase)
		if err := storeInventoryJournalRecord(t.Context(), j, record); err != nil {
			t.Fatal(err)
		}
	}
	got := loadTestRecord(t, j, journalRecord(t, f, Closed).Owner.Slot)
	if got.Phase != Closed || got.Projection != "" {
		t.Fatal("legacy record did not remain readable")
	}
}
