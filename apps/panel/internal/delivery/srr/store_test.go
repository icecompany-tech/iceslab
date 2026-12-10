package srr

import (
	"bytes"
	"context"
	"crypto/sha256"
	"fmt"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/mirror"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/render"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/snapshot"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
	subs "github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/contract"
)

// A separate schema gives competing transactions different connections to the same
// rule table without sharing public rule IDs or operator settings with other tests.
func isolatedStore(t *testing.T) *Store {
	t.Helper()
	dsn := os.Getenv("PANEL_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("requires PANEL_TEST_DATABASE_URL")
	}
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		t.Fatal(err)
	}
	admin, err := pgxpool.NewWithConfig(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(admin.Close)
	name := "srr_test_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	ident := pgx.Identifier{name}.Sanitize()
	if _, err = admin.Exec(t.Context(), "CREATE SCHEMA "+ident); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, e := admin.Exec(context.Background(), "DROP SCHEMA "+ident+" CASCADE"); e != nil {
			t.Error(e)
		}
	})
	cfg = cfg.Copy()
	cfg.ConnConfig.RuntimeParams["search_path"] = ident + ",public"
	pool, err := pgxpool.NewWithConfig(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	for _, table := range []string{"subscription_response_rules", "subscription_templates", "app_settings"} {
		if _, err = pool.Exec(t.Context(), "CREATE TABLE "+table+" (LIKE public."+table+" INCLUDING ALL)"); err != nil {
			t.Fatal(err)
		}
	}
	return NewStore(pool)
}

func TestRuleOrderAndIssuedFormat(t *testing.T) {
	s := isolatedStore(t)
	ctx := t.Context()
	add := func(name, pattern, format string, priority int32) uuid.UUID {
		t.Helper()
		r, err := s.save(ctx, nil, edit{name: &name, pattern: &pattern, format: &format, priority: &priority, enabled: new(true)})
		if err != nil {
			t.Fatal(err)
		}
		return r.ID
	}
	a := add("First", "(?i)(?<=^Sample/)[0-9]", "raw", 10)
	b := add("Second", "(?i)(?<=^Sample/)(?<!old/)[0-9]", "plain", 10)
	c := add("Third", "(?i)^Sample/", "json", 9999)
	last := add("Default", ".*", "raw", 10000)
	// Remove millisecond ties from this fixture before checking the two competing proposals.
	if _, err := s.pool.Exec(ctx, "UPDATE subscription_response_rules SET created_at='2026-01-01T00:00:00Z' WHERE id=$1", a); err != nil {
		t.Fatal(err)
	}
	expected := []uuid.UUID{a, b, c, last}
	if got, err := s.reorder(ctx, expected, []uuid.UUID{last, a, b, c}); err != nil || got.Error != "SRR_FALLBACK_LAST" {
		t.Fatalf("fallback: %+v, %v", got, err)
	}
	type attempt struct {
		order ruleOrder
		err   error
	}
	results := make(chan attempt, 2)
	for _, ids := range [][]uuid.UUID{{b, c, a, last}, {c, b, a, last}} {
		go func() { result, err := s.reorder(ctx, expected, ids); results <- attempt{result, err} }()
	}
	first, second := <-results, <-results
	if first.err != nil || second.err != nil {
		t.Fatalf("competing orders: %v, %v", first.err, second.err)
	}
	if first.order.Error != "" {
		first, second = second, first
	}
	winner := first.order.IDs
	if first.order.Error != "" || second.order.Error != "SRR_ORDER_CONFLICT" || !slices.Equal(winner, second.order.IDs) {
		t.Fatalf("inconsistent outcomes %+v %+v", first, second)
	}
	retry, err := s.reorder(ctx, expected, winner)
	if err != nil || retry.Error != "" || !slices.Equal(winner, retry.IDs) {
		t.Fatal("retry of committed order failed", err)
	}
	rows, err := s.list(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for i, r := range rows {
		if r.ID != winner[i] || r.Priority != []int32{10, 11, 9999, 10000}[i] {
			t.Fatalf("unexpected slot %+v", r)
		}
	}
	// The same database change must alter the ordered snapshot and the selected client format.
	const token = "sample-stand-link"
	at := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)
	read := func(want string) {
		t.Helper()
		settings, err := snapshot.ReadDirectSettings(ctx, s.pool)
		if err != nil {
			t.Fatal(err)
		}
		snap := snapshot.Snapshot{Format: snapshot.FormatVersion, BuiltAt: at, DirectSettings: settings,
			Users:       []subs.UserRecord{{ID: "u", Status: "active", TokenSHA256: fmt.Sprintf("%x", sha256.Sum256([]byte(token))), SquadIDs: []string{"s"}, Credentials: subs.Credentials{XrayUUID: "fixture"}}},
			Squads:      []subs.SquadRecord{{ID: "s", HostGrant: &subs.SquadHostGrant{ProfileIDs: []string{"p"}, HostIDs: []string{"h"}}}},
			DirectHosts: []snapshot.DirectHost{{ID: "h", BindingID: "binding", NodeID: "n", ProfileID: "p", Kind: "vless", Full: &snapshot.FullHostOptions{ExtendedFormats: true, ClientFormatBlocks: new([]string{})}, Link: render.RealityLink{Host: "fixture.example", Port: 443, Name: "example"}}},
		}
		wire, err := snapshot.Encode(snap)
		if err != nil {
			t.Fatal(err)
		}
		got, err := snapshot.Decode(bytes.NewReader(wire))
		if err != nil {
			t.Fatal(err)
		}
		m := mirror.New(kernel.FixedClock(at))
		if err = m.Apply("test", got, nil); err != nil {
			t.Fatal(err)
		}
		p, err := m.Prepare(token, mirror.ClientRequest{UserAgent: "sample/2"})
		if err != nil || p.Format != want {
			t.Fatalf("delivery got %s, want %s: %v", p.Format, want, err)
		}
		if want == "raw" {
			body, err := p.Render(at)
			if err != nil || !strings.HasPrefix(body, "vless://") {
				t.Fatal("raw file lost after reorder", err)
			}
		}
	}
	read(rows[0].Format)
	restored, err := s.reorder(ctx, winner, expected)
	if err != nil || restored.Error != "" {
		t.Fatal("cannot restore first order", err)
	}
	read("raw")

	// Force the database to reject the transaction at COMMIT, after every row
	// has been staged, and check that publication sees the preceding order.
	baseline, err := s.list(ctx)
	if err != nil {
		t.Fatal(err)
	}
	_, err = s.pool.Exec(ctx, `CREATE FUNCTION refuse_reorder() RETURNS trigger LANGUAGE plpgsql AS
		$$ BEGIN RAISE EXCEPTION 'fixture rejects commit'; END $$;
		CREATE CONSTRAINT TRIGGER reject_order AFTER UPDATE ON subscription_response_rules
		DEFERRABLE INITIALLY DEFERRED FOR EACH ROW EXECUTE FUNCTION refuse_reorder()`)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.reorder(ctx, expected, winner); err == nil {
		t.Fatal("commit refusal was lost")
	}
	previous, err := s.list(ctx)
	if err != nil || !reflect.DeepEqual(previous, baseline) {
		t.Fatalf("rollback changed ordering or timestamps: %v", err)
	}
	read("raw")
}
